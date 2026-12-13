package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// profile describes one local CLI agent backend configuration.
type profile struct {
	Name        string   `json:"name"`
	Backend     string   `json:"backend"`
	Model       string   `json:"model"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
	Command     []string `json:"command"` // argv template; {model} and {prompt} are substituted
}

// profileStore holds all configured profiles.
type profileStore struct {
	profiles map[string]*profile
	order    []string // preserve insertion order for list_models
}

// loadProfiles reads and validates the profiles JSON file. Returns nil if the
// file does not exist (feature disabled).
func loadProfiles(path string) (*profileStore, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil // feature disabled
		}
		return nil, fmt.Errorf("read profiles: %w", err)
	}
	var doc struct {
		Profiles []profile `json:"profiles"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse profiles: %w", err)
	}
	store := &profileStore{profiles: make(map[string]*profile, len(doc.Profiles))}
	for i := range doc.Profiles {
		p := &doc.Profiles[i]
		if err := validateProfile(p); err != nil {
			return nil, fmt.Errorf("profile[%d]: %w", i, err)
		}
		if _, dup := store.profiles[p.Name]; dup {
			return nil, fmt.Errorf("duplicate profile name %q", p.Name)
		}
		store.profiles[p.Name] = p
		store.order = append(store.order, p.Name)
	}
	return store, nil
}

func validateProfile(p *profile) error {
	if strings.TrimSpace(p.Name) == "" {
		return fmt.Errorf("name is required")
	}
	if strings.TrimSpace(p.Backend) == "" {
		return fmt.Errorf("backend is required")
	}
	if len(p.Command) == 0 {
		return fmt.Errorf("command must not be empty")
	}
	// Check for unknown placeholders in the command template.
	allowed := map[string]bool{"{model}": true, "{prompt}": true}
	for _, arg := range p.Command {
		for _, ph := range extractPlaceholders(arg) {
			if !allowed[ph] {
				return fmt.Errorf("unknown placeholder %q in command", ph)
			}
		}
	}
	return nil
}

// extractPlaceholders finds all {xxx} tokens in s.
func extractPlaceholders(s string) []string {
	var out []string
	for i := 0; i < len(s); i++ {
		if s[i] == '{' {
			if j := strings.IndexByte(s[i:], '}'); j > 0 {
				out = append(out, s[i:i+j+1])
				i += j
			}
		}
	}
	return out
}

// BuildArgv substitutes {model} and {prompt} in the command template. If
// {prompt} is absent, the prompt is appended as the last argument.
func (p *profile) BuildArgv(prompt string) ([]string, error) {
	// Windows .cmd/.ps1 shims (such as pi.cmd / pi.ps1) truncate command-line
	// arguments at raw CR/LF bytes. Collapse newlines so multi-line prompts
	// reach the backend intact.
	if runtime.GOOS == "windows" && strings.ContainsAny(prompt, "\r\n") {
		prompt = strings.ReplaceAll(prompt, "\r\n", "\n")
		prompt = strings.ReplaceAll(prompt, "\r", "\n")
		prompt = strings.Join(strings.Split(prompt, "\n"), " ")
	}
	argv := make([]string, 0, len(p.Command)+1)
	hasPrompt := false
	for _, arg := range p.Command {
		sub := strings.ReplaceAll(arg, "{model}", p.Model)
		if strings.Contains(sub, "{prompt}") {
			sub = strings.ReplaceAll(sub, "{prompt}", prompt)
			hasPrompt = true
		}
		argv = append(argv, sub)
	}
	if !hasPrompt {
		argv = append(argv, prompt)
	}
	return argv, nil
}

// profileByName looks up a profile by name. Returns nil if not found.
func (s *server) profileByName(name string) (*profile, bool) {
	if s.profiles == nil {
		return nil, false
	}
	p, ok := s.profiles.profiles[name]
	return p, ok
}

// profileList returns all profiles in insertion order.
func (s *server) profileList() []*profile {
	if s.profiles == nil {
		return nil
	}
	out := make([]*profile, 0, len(s.profiles.order))
	for _, name := range s.profiles.order {
		out = append(out, s.profiles.profiles[name])
	}
	return out
}

// backendAvailable checks whether the backend executable for a profile can be
// found on PATH. For pi, look up "pi"; for opencode/openchamber, look up
// "opencode"; etc. The mapping is derived from command[0].
func backendAvailable(p *profile) bool {
	if len(p.Command) == 0 {
		return false
	}
	cmd0 := p.Command[0]
	// Strip any path prefix; we only care about the executable name.
	if idx := strings.LastIndexAny(cmd0, `/\`); idx >= 0 {
		cmd0 = cmd0[idx+1:]
	}
	// On Windows, strip .exe/.cmd/.ps1 suffixes for lookup.
	cmd0 = strings.TrimSuffix(cmd0, ".exe")
	cmd0 = strings.TrimSuffix(cmd0, ".cmd")
	cmd0 = strings.TrimSuffix(cmd0, ".ps1")
	_, err := exec.LookPath(cmd0)
	return err == nil
}

// auditJobStart records a job_start event with profile metadata.
func (s *server) auditJobStart(profileName, model, jobID string) {
	if s.audit == nil {
		return
	}
	args, _ := json.Marshal(map[string]string{
		"job_id":  jobID,
		"profile": profileName,
		"model":   model,
	})
	s.audit.Write(auditRecord{
		Time: time.Now().Format(time.RFC3339),
		Tool: "job_start",
		Args: args,
		OK:   true,
	})
}
