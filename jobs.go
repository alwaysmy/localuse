package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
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

var sensitiveEnv = regexp.MustCompile(`(?i)(api[_-]?key|private[_-]?key|access[_-]?key|auth[_-]?key|secret|token|password|passwd|credential)`)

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
	Owner     string    `json:"-"`
	RequestID string    `json:"-"`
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
	jobObj      uintptr
	mu          sync.Mutex
	stdinMu     sync.Mutex
	stdin       io.WriteCloser
	stdinClosed bool
	cancel      context.CancelFunc
	done        chan struct{}
	closeOnce   sync.Once

	cancelRequested bool
	finalStdout     int64
	finalStderr     int64
	outputErr       bool
}

func (j *job) ownerID() string {
	if j.Owner == "" {
		return legacyClientID
	}
	return j.Owner
}

type jobState struct {
	status      string
	ended       bool
	exitCode    int
	durationMS  int64
	stdoutBytes int64
	stderrBytes int64
	outputErr   bool
	endedAt     time.Time
}

func (j *job) outputState() jobState {
	j.mu.Lock()
	defer j.mu.Unlock()
	state := jobState{status: j.Status, ended: !j.EndedAt.IsZero(), exitCode: j.ExitCode,
		stdoutBytes: j.finalStdout, stderrBytes: j.finalStderr, outputErr: j.outputErr, endedAt: j.EndedAt}
	if state.ended {
		state.durationMS = j.EndedAt.Sub(j.StartedAt).Milliseconds()
	}
	return state
}

type finishedJob struct {
	id      string
	endedAt time.Time
}

type jobManager struct {
	mu           sync.Mutex
	jobs         map[string]*job
	finished     []finishedJob // published completion order, not launch order
	readers      map[string]int
	expired      map[string]string // bounded tombstones: job ID -> former owner
	expiredOrder []string
	dir          string
	maxJobs      int
	maxRetain    int
	maxRecords   int
	minRetention time.Duration
	runningN     int // also counts reservations that have not started the process
}

const (
	maxRetainedJobs         = 50
	minFinishedJobRetention = 2 * time.Minute
	hardRetainedJobLimit    = 256
)

func newJobManager(dir string, maxConcurrent int) (*jobManager, error) {
	if maxConcurrent <= 0 {
		maxConcurrent = 256
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &jobManager{
		jobs: map[string]*job{}, readers: map[string]int{}, expired: map[string]string{},
		dir: dir, maxJobs: maxConcurrent, maxRetain: maxRetainedJobs,
		maxRecords: hardRetainedJobLimit + maxConcurrent, minRetention: minFinishedJobRetention,
	}, nil
}

func (m *jobManager) start(ctx context.Context, s *server, workspace, command, cwd, shellName string, timeout time.Duration, interactive bool) (*job, error) {
	spec, err := resolveShell(shellName, interactive)
	if err != nil {
		return nil, err
	}
	return m.startCmd(ctx, s, workspace, spec.Path, spec.Args(command), command, spec.Name, cwd, timeout, interactive, false, "", "")
}

// startArgv runs a prepared profile command directly, bypassing the shell.
func (m *jobManager) startArgv(ctx context.Context, s *server, workspace string, argv []string, cwd string, timeout time.Duration, interactive bool, profileName, modelName string) (*job, error) {
	if len(argv) == 0 {
		return nil, fmt.Errorf("argv is empty")
	}
	return m.startCmd(ctx, s, workspace, argv[0], argv[1:], strings.Join(argv, " "), profileName, cwd, timeout, interactive, true, profileName, modelName)
}

func (m *jobManager) startCmd(caller context.Context, s *server, workspace, path string, args []string, command, shellLabel, cwd string, timeout time.Duration, interactive, profile bool, profileName, modelName string) (*job, error) {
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
	evicted := m.evictLocked(time.Now())
	if m.runningN >= m.maxJobs {
		m.mu.Unlock()
		removeEvictedFiles(evicted)
		return nil, errf("jobs_busy", "running-job capacity reached (%d); wait for a job to finish", m.maxJobs)
	}
	if len(m.finished)+m.runningN >= m.maxRecords {
		m.mu.Unlock()
		removeEvictedFiles(evicted)
		return nil, errf("jobs_retention_full", "retained output capacity reached; retry after the minimum retention window")
	}
	m.runningN++
	m.mu.Unlock()
	removeEvictedFiles(evicted)

	// The HTTP caller's context ends when a request or connection ends; this
	// detached job is instead bounded by its own wall-clock lifetime.
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	started := false
	defer func() {
		if !started {
			cancel()
			m.mu.Lock()
			m.runningN--
			m.mu.Unlock()
		}
	}()

	id := "job-" + time.Now().UTC().Format("20060102-150405") + "-" + randomHex(16)
	cmd := hiddenCmd(ctx, path, args...)
	cmd.Dir = absCwd
	cmd.Env = filteredEnv()

	outPath := filepath.Join(m.dir, id+".out")
	errPath := filepath.Join(m.dir, id+".err")
	outFile, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	defer func() {
		if !started {
			_ = outFile.Close()
			_ = os.Remove(outPath)
		}
	}()
	errFile, err := os.OpenFile(errPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	defer func() {
		if !started {
			_ = errFile.Close()
			_ = os.Remove(errPath)
		}
	}()
	cmd.Stdout = outFile
	cmd.Stderr = errFile

	// Non-interactive commands see EOF immediately. Only explicitly interactive
	// jobs retain a parent-side pipe for job_control(action="input").
	var stdinPipe io.WriteCloser
	if interactive {
		stdinPipe, err = cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
		defer func() {
			if !started {
				_ = stdinPipe.Close()
			}
		}()
	} else {
		nul, err := os.Open(os.DevNull)
		if err != nil {
			return nil, err
		}
		cmd.Stdin = nul
		defer nul.Close()
	}

	j := &job{
		ID: id, Owner: clientFromContext(caller), Workspace: workspace,
		Command: command, Cwd: absCwd, Shell: shellLabel, Status: "running",
		StartedAt: time.Now(), OutPath: outPath, ErrPath: errPath,
		stdin: stdinPipe, cancel: cancel, done: make(chan struct{}),
	}
	if trace := traceFromContext(caller); trace != nil {
		j.RequestID = trace.id
	}
	if err := caller.Err(); err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	started = true
	j.pid = cmd.Process.Pid
	if jobObj, jobErr := newJobObject(); jobErr == nil && jobObj != 0 {
		if assignErr := assignToJob(jobObj, j.pid); assignErr != nil {
			log.Printf("job %s: assignToJob(pid=%d) failed: %v; falling back to killProcessTree", id, j.pid, assignErr)
			closeRawJobObject(jobObj)
		} else {
			// Store before publishing the job. Only the waiter closes the handle.
			j.jobObj = jobObj
		}
	}

	observeJob(caller, j)
	kind := "command"
	auditRec := auditRecord{
		Event:     "job_started",
		ClientID:  j.Owner,
		RequestID: j.RequestID,
		Workspace: j.Workspace,
		JobID:     id,
		Status:    "running",
		Code:      kind,
		OK:        true,
	}
	if profile {
		auditRec.Code = "profile"
		auditRec.Profile = profileName
		auditRec.Model = modelName
	} else {
		redacted, _ := redactText(command, s.currentKey())
		flat := strings.Join(strings.Fields(redacted), " ")
		auditRec.Command = truncate(flat, 120)
	}
	s.writeAudit(auditRec)
	m.mu.Lock()
	m.jobs[id] = j
	m.mu.Unlock()

	go func() {
		waitErr := cmd.Wait()
		// With a Windows Job Object this also ends any bound descendants.
		// Stop the tree before capturing the lengths clients are allowed to read.
		closeJobObject(j)
		outInfo, outErr := outFile.Stat()
		errInfo, errErr := errFile.Stat()
		outClose, errClose := outFile.Close(), errFile.Close()
		if stdinPipe != nil {
			j.stdinMu.Lock()
			j.stdinClosed = true
			_ = stdinPipe.Close()
			j.stdinMu.Unlock()
		}

		j.mu.Lock()
		switch {
		case waitErr == nil:
			j.Status = "succeeded"
		case ctx.Err() == context.DeadlineExceeded:
			j.Status = "timed_out"
		case ctx.Err() == context.Canceled:
			j.Status = "canceled"
		default:
			j.Status = "failed"
		}
		j.ExitCode = -1
		if cmd.ProcessState != nil {
			j.ExitCode = cmd.ProcessState.ExitCode()
		}
		j.EndedAt = time.Now()
		j.outputErr = outErr != nil || errErr != nil || outClose != nil || errClose != nil
		if outErr == nil {
			j.finalStdout = outInfo.Size()
		}
		if errErr == nil {
			j.finalStderr = errInfo.Size()
		}
		status, code, endedAt := j.Status, j.ExitCode, j.EndedAt
		outputErr := j.outputErr
		j.mu.Unlock()

		rec := auditRecord{Event: "job_finished", ClientID: j.Owner, RequestID: j.RequestID,
			Workspace: j.Workspace, JobID: id, Status: status, ExitCode: &code,
			Duration: endedAt.Sub(j.StartedAt).Milliseconds(), OK: status == "succeeded" && !outputErr}
		if outputErr {
			rec.Code = "job_output_unavailable"
		}
		s.writeAudit(rec)

		m.mu.Lock()
		m.runningN--
		m.finished = append(m.finished, finishedJob{id: id, endedAt: time.Now()})
		close(j.done)
		evicted := m.evictLocked(time.Now())
		m.mu.Unlock()
		removeEvictedFiles(evicted)
		cancel()
	}()
	return j, nil
}

// get/list without a principal are only for the trusted local operator UI.
func (m *jobManager) get(id string) (*job, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	return j, ok
}

func (m *jobManager) list() []*job {
	return m.listOwned("")
}

func (m *jobManager) listOwned(owner string) []*job {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*job, 0, len(m.jobs))
	for _, j := range m.jobs {
		if owner == "" || j.ownerID() == owner {
			out = append(out, j)
		}
	}
	return out
}

// acquireOwned pins the output until the request (including long poll) is done.
func (s *server) acquireOwnedJob(ctx context.Context, id string) (*job, func(), error) {
	if s.jobs == nil {
		return nil, nil, errf("jobs_unavailable", "job manager is not initialized")
	}
	m := s.jobs
	owner := clientFromContext(ctx)
	m.mu.Lock()
	j := m.jobs[id]
	oldOwner := m.expired[id]
	if j != nil && j.ownerID() == owner {
		m.readers[id]++
		m.mu.Unlock()
		observeJob(ctx, j)
		return j, func() {
			m.mu.Lock()
			m.readers[id]--
			if m.readers[id] == 0 {
				delete(m.readers, id)
			}
			evicted := m.evictLocked(time.Now())
			m.mu.Unlock()
			removeEvictedFiles(evicted)
		}, nil
	}
	m.mu.Unlock()
	if oldOwner == owner {
		return nil, nil, errf("job_expired", "job output has expired")
	}
	if j != nil || oldOwner != "" {
		// Attribute the denial without giving this client or the log entry
		// another owner's job ID, workspace, command or identity.
		s.auditRequest(ctx, auditRecord{Event: "job_access_denied", Code: "not_owner"})
	}
	return nil, nil, errf("job_not_found", "unknown job")
}

// Reclaim completed work oldest-first only above the soft count and after
// the minimum download window. A busy reader wins over eviction.
// Returns output file paths to delete after releasing m.mu.
func (m *jobManager) evictLocked(now time.Time) []string {
	excess := len(m.finished) - m.maxRetain
	if excess <= 0 {
		return nil
	}
	var toRemove []string
	kept := m.finished[:0]
	for _, done := range m.finished {
		if excess == 0 || now.Sub(done.endedAt) < m.minRetention || m.readers[done.id] > 0 {
			kept = append(kept, done)
			continue
		}
		if j := m.jobs[done.id]; j != nil {
			for _, path := range []string{j.OutPath, j.ErrPath} {
				if path != "" {
					toRemove = append(toRemove, path)
				}
			}
			delete(m.jobs, done.id)
			m.expired[done.id] = j.ownerID()
			m.expiredOrder = append(m.expiredOrder, done.id)
			if len(m.expiredOrder) > hardRetainedJobLimit {
				delete(m.expired, m.expiredOrder[0])
				m.expiredOrder = m.expiredOrder[1:]
			}
		}
		excess--
	}
	m.finished = kept
	return toRemove
}

func removeEvictedFiles(paths []string) {
	for _, path := range paths {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			log.Printf("cannot remove expired job output %s: %v", path, err)
		}
	}
}

func (j *job) snapshot() map[string]any {
	return j.snapshotForState(j.outputState())
}

const maxJobCommandSummaryRunes = 240

func truncateJobCommand(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return fmt.Sprintf("%s... (%d chars)", string(r[:maxRunes]), len(r))
}

func (j *job) snapshotForState(state jobState) map[string]any {
	payload := map[string]any{
		"job_id":     j.ID,
		"command":    truncateJobCommand(j.Command, maxJobCommandSummaryRunes),
		"cwd":        j.Cwd,
		"shell":      j.Shell,
		"status":     state.status,
		"started_at": j.StartedAt.Format(time.RFC3339),
		"out_path":   j.OutPath,
		"err_path":   j.ErrPath,
	}
	if j.Workspace != "" {
		payload["workspace"] = j.Workspace
	}
	if state.ended {
		payload["exit_code"] = state.exitCode
		payload["ended_at"] = state.endedAt.Format(time.RFC3339)
		payload["duration_ms"] = state.durationMS
	}
	return payload
}

func readFrom(path string, offset int64, budget int) (string, int64, int64, bool) {
	page, err := readJobStream(path, offset, budget, false, 0)
	if err != nil {
		return "", offset, 0, false
	}
	return page.Data, page.NextOffset, page.TotalBytes, page.HasMore
}

func jobResult(j *job, budget int) toolOutput {
	state := j.outputState()
	meta, _ := json.MarshalIndent(j.snapshotForState(state), "", "  ")
	stdout, stderr, err := readJobTails(j, state, budget)
	if err != nil {
		return toolOutput{Text: string(meta) + "\n\n[job_output_unavailable] retrieve the job status with job_query"}
	}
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
			return s.workspaceLabel(base), base, nil
		}
		resolved, rerr := s.resolvePathAt(base, cwd)
		if rerr != nil {
			return "", "", rerr
		}
		if !hasPathPrefix(resolved, base) {
			return "", "", errf("invalid_path", "cwd %q must stay inside workspace %q", cwd, ws)
		}
		return s.workspaceLabel(base), resolved, nil
	}

	if s.workspaces != nil {
		list := s.workspaces.list()
		if len(list) > 1 {
			if cwd != "" && filepath.IsAbs(cwd) {
				resolved, rerr := s.resolvePath(cwd)
				if rerr != nil {
					return "", "", rerr
				}
				if root := innermostWorkspace(resolved, s.currentRoots()); root != "" {
					return s.workspaceLabel(root), resolved, nil
				}
				if s.externalPathsAllowed() {
					return "external", resolved, nil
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
	if innermostWorkspace(resolved, s.currentRoots()) == "" && s.externalPathsAllowed() {
		return "external", resolved, nil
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
		Profile         string `json:"profile"`
		Prompt          string `json:"prompt"`
		Model           string `json:"model"`
		ReasoningEffort string `json:"reasoning_effort"`
		Background      bool   `json:"background"`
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

	observeWorkspace(ctx, wsName)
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
		argv, argvErr := prof.BuildArgvWithOptions(a.Prompt, strings.TrimSpace(a.Model), strings.TrimSpace(a.ReasoningEffort))
		if argvErr != nil {
			return toolOutput{}, errf("invalid_profile", "profile %q: %v", profileName, argvErr)
		}
		if err := s.checkCommandAllowedInCwd(strings.Join(prof.Command, " "), absCwd); err != nil {
			return toolOutput{}, err
		}
		effectiveModel := strings.TrimSpace(a.Model)
		if effectiveModel == "" {
			effectiveModel = prof.Model
		}
		j, err = s.jobs.startArgv(ctx, s, wsName, argv, absCwd, lifetime, a.Interactive, profileName, effectiveModel)
		if err != nil {
			return toolOutput{}, jobStartError(err)
		}
	} else {
		if err := s.checkCommandAllowedInCwd(commandText, absCwd); err != nil {
			return toolOutput{}, err
		}
		j, err = s.jobs.start(ctx, s, wsName, commandText, absCwd, s.shell, lifetime, a.Interactive)
		if err != nil {
			return toolOutput{}, jobStartError(err)
		}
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
		pending.Text += fmt.Sprintf("\n[wait ended] job_id=%s; use job_query to get the current status and any remaining output", j.ID)
		return pending, nil
	case <-ctx.Done():
		pending := jobResult(j, 4096)
		pending.Text += fmt.Sprintf("\n[request ended] job_id=%s; use job_query to get the current status and any remaining output", j.ID)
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

func jobStartError(err error) error {
	var toolErr *toolError
	if errors.As(err, &toolErr) {
		return toolErr
	}
	return errf("exec_failed", "%v", err)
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
	j, release, err := s.acquireOwnedJob(ctx, a.JobID)
	if err != nil {
		return toolOutput{}, err
	}
	defer release()
	text := a.Input
	appendNewline := true
	if a.AppendNewline != nil {
		appendNewline = *a.AppendNewline
	}
	if appendNewline {
		text += "\n"
	}
	j.mu.Lock()
	status := j.Status
	j.mu.Unlock()
	if status != "running" {
		return toolOutput{}, errf("job_finished", "job %s already finished (%s)", j.ID, status)
	}
	j.stdinMu.Lock()
	defer j.stdinMu.Unlock()
	if j.stdin == nil {
		return toolOutput{}, errf("no_stdin", "job %s has no stdin pipe", j.ID)
	}
	if j.stdinClosed {
		return toolOutput{}, errf("job_finished", "job %s stdin already closed", j.ID)
	}
	if _, err := io.WriteString(j.stdin, text); err != nil {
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
	j, release, err := s.acquireOwnedJob(ctx, a.JobID)
	if err != nil {
		return toolOutput{}, err
	}
	defer release()
	previous, err := s.cancelJobAs(ctx, j)
	if err != nil {
		return toolOutput{}, err
	}
	if previous != "" {
		return toolOutput{Text: "job already finished: " + previous}, nil
	}
	meta, _ := json.MarshalIndent(j.snapshot(), "", "  ")
	return toolOutput{Text: "cancel requested" + string(rune(10)) + string(meta)}, nil
}

// cancelJob is the local operator entry point. The MCP handler must first
// perform an ownership lookup and uses its own authenticated context.
func (s *server) cancelJob(j *job) (string, error) {
	return s.cancelJobAs(withRequestTrace(withClient(context.Background(), operatorClientID)), j)
}

func (s *server) requestJobCancel(ctx context.Context, j *job) (status string, first bool) {
	j.mu.Lock()
	status = j.Status
	first = status == "running" && !j.cancelRequested
	if first {
		j.cancelRequested = true
	}
	j.mu.Unlock()
	if first {
		s.auditRequest(ctx, auditRecord{Event: "job_cancel_requested", Workspace: j.Workspace,
			JobID: j.ID, JobOwner: j.ownerID(), Status: status, OK: true})
		// The exec context cancels the exact process we started. The waiter
		// closes the Job Object for its descendants; no stale PID is reused.
		j.cancel()
	}
	return status, first
}

func (s *server) cancelJobAs(ctx context.Context, j *job) (string, error) {
	status, _ := s.requestJobCancel(ctx, j)
	if status != "running" {
		return status, nil
	}
	select {
	case <-j.done:
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
	}
	return "", nil
}

// cancelAllRunning reports how many additional jobs were asked to stop.
func (s *server) cancelAllRunning() int {
	if s.jobs == nil {
		return 0
	}
	ctx := withRequestTrace(withClient(context.Background(), operatorClientID))
	var targeted []*job
	for _, j := range s.jobs.list() {
		if _, first := s.requestJobCancel(ctx, j); first {
			targeted = append(targeted, j)
		}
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
