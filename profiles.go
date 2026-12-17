package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// profile describes one local CLI agent backend configuration.
type profile struct {
	Name            string   `json:"name"`
	Backend         string   `json:"backend"`
	Model           string   `json:"model"`
	ReasoningEffort string   `json:"reasoning_effort,omitempty"`
	Description     string   `json:"description"`
	Tags            []string `json:"tags"`
	Command         []string `json:"command"` // argv template; {model}, {reasoning_effort}, {dsh_model_patch}, and {prompt} are substituted
	Enabled         *bool    `json:"enabled,omitempty"`
}

func (p *profile) isEnabled() bool {
	if p == nil || p.Enabled == nil {
		return true
	}
	return *p.Enabled
}

// profileStore holds all configured profiles and persists edits atomically.
type profileStore struct {
	mu       sync.RWMutex
	path     string
	profiles map[string]*profile
	order    []string // preserve insertion order for list_models
}

// loadProfiles reads and validates the profiles JSON file. If the file does not
// exist, returns an empty store bound to path so the UI can create profiles.
func loadProfiles(path string) (*profileStore, error) {
	store := &profileStore{
		path:     path,
		profiles: make(map[string]*profile),
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return store, nil
		}
		return nil, fmt.Errorf("read profiles: %w", err)
	}
	var doc struct {
		Profiles []profile `json:"profiles"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse profiles: %w", err)
	}
	for i := range doc.Profiles {
		p := doc.Profiles[i]
		if err := validateProfile(&p); err != nil {
			return nil, fmt.Errorf("profile[%d]: %w", i, err)
		}
		if _, dup := store.profiles[p.Name]; dup {
			return nil, fmt.Errorf("duplicate profile name %q", p.Name)
		}
		cp := p
		store.profiles[p.Name] = &cp
		store.order = append(store.order, p.Name)
	}
	return store, nil
}

func (ps *profileStore) upsert(p profile) error {
	p.Name = strings.TrimSpace(p.Name)
	p.Backend = strings.TrimSpace(p.Backend)
	p.Model = strings.TrimSpace(p.Model)
	p.Description = strings.TrimSpace(p.Description)
	if err := validateProfile(&p); err != nil {
		return err
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.profiles == nil {
		ps.profiles = make(map[string]*profile)
	}
	if _, exists := ps.profiles[p.Name]; !exists {
		ps.order = append(ps.order, p.Name)
	}
	cp := p
	ps.profiles[p.Name] = &cp
	return ps.saveLocked()
}

func (ps *profileStore) remove(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("name is required")
	}
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if _, exists := ps.profiles[name]; !exists {
		return fmt.Errorf("unknown profile %q", name)
	}
	delete(ps.profiles, name)
	next := make([]string, 0, len(ps.order))
	for _, n := range ps.order {
		if n != name {
			next = append(next, n)
		}
	}
	ps.order = next
	return ps.saveLocked()
}

func (ps *profileStore) saveLocked() error {
	if strings.TrimSpace(ps.path) == "" {
		return nil
	}
	doc := struct {
		Profiles []profile `json:"profiles"`
	}{
		Profiles: make([]profile, 0, len(ps.order)),
	}
	for _, name := range ps.order {
		if p, ok := ps.profiles[name]; ok {
			doc.Profiles = append(doc.Profiles, *p)
		}
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal profiles: %w", err)
	}
	data = append(data, '\n')
	if dir := filepath.Dir(ps.path); dir != "" && dir != "." {
		_ = os.MkdirAll(dir, 0o755)
	}
	tmp := ps.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("write profiles tmp: %w", err)
	}
	if err := os.Rename(tmp, ps.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replace profiles: %w", err)
	}
	return nil
}

func normalizeReasoningEffort(raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "", "off", "minimal", "low", "medium", "high", "xhigh", "max", "auto":
		return v, nil
	default:
		return "", fmt.Errorf("invalid reasoning_effort %q (allowed: off, minimal, low, medium, high, xhigh, max, auto)", raw)
	}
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
	eff, err := normalizeReasoningEffort(p.ReasoningEffort)
	if err != nil {
		return err
	}
	p.ReasoningEffort = eff
	// Check for unknown placeholders in the command template.
	allowed := map[string]bool{
		"{model}":            true,
		"{prompt}":           true,
		"{dsh_model_patch}":  true,
		"{reasoning_effort}": true,
	}
	for _, arg := range p.Command {
		for _, ph := range extractPlaceholders(arg) {
			if !allowed[ph] {
				return fmt.Errorf("unknown placeholder %q in command", ph)
			}
		}
	}
	return nil
}

// writeDSHModelPatch writes a deterministic cordis patch file in os.TempDir()
// that overrides dsh's agent-default-model to the requested Magpie model ID
// (and optional reasoningEffort).
func writeDSHModelPatch(model, reasoningEffort string) (string, error) {
	key := model
	if reasoningEffort != "" {
		key = model + "\x00" + reasoningEffort
	}
	sum := sha256.Sum256([]byte(key))
	name := "localuse-dsh-model-" + hex.EncodeToString(sum[:8]) + ".yml"
	path := filepath.Join(os.TempDir(), name)
	var b strings.Builder
	fmt.Fprintf(&b, "- id: agent-default-model\n  config:\n    provider: magpie\n    model: %s\n", strconv.Quote(model))
	if reasoningEffort != "" {
		fmt.Fprintf(&b, "    reasoningEffort: %s\n", strconv.Quote(reasoningEffort))
	}
	body := b.String()
	if existing, err := os.ReadFile(path); err == nil && string(existing) == body {
		return path, nil
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		return "", fmt.Errorf("write dsh model patch: %w", err)
	}
	return path, nil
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

// BuildArgv substitutes {model} (using p.Model) and {prompt} in the command template.
func (p *profile) BuildArgv(prompt string) ([]string, error) {
	return p.BuildArgvWithOptions(prompt, "", "")
}

// BuildArgvWithModel substitutes {model} (using modelOverride when non-empty,
// otherwise p.Model) and {prompt} in the command template.
func (p *profile) BuildArgvWithModel(prompt, modelOverride string) ([]string, error) {
	return p.BuildArgvWithOptions(prompt, modelOverride, "")
}

// BuildArgvWithOptions substitutes {model}, {reasoning_effort},
// {dsh_model_patch}, and {prompt} in the command template, and applies
// backend-specific reasoning effort flags when an effective reasoning effort is
// configured (via effortOverride or p.ReasoningEffort).
func (p *profile) BuildArgvWithOptions(prompt, modelOverride, effortOverride string) ([]string, error) {
	// Windows .cmd/.ps1 shims (such as pi.cmd / pi.ps1) truncate command-line
	// arguments at raw CR/LF bytes. Collapse newlines so multi-line prompts
	// reach the backend intact.
	if runtime.GOOS == "windows" && strings.ContainsAny(prompt, "\r\n") {
		prompt = strings.ReplaceAll(prompt, "\r\n", "\n")
		prompt = strings.ReplaceAll(prompt, "\r", "\n")
		prompt = strings.Join(strings.Split(prompt, "\n"), " ")
	}
	effModel := strings.TrimSpace(modelOverride)
	if effModel == "" {
		effModel = p.Model
	}
	effEffort := p.ReasoningEffort
	if strings.TrimSpace(effortOverride) != "" {
		var err error
		effEffort, err = normalizeReasoningEffort(effortOverride)
		if err != nil {
			return nil, err
		}
	} else if effEffort != "" {
		var err error
		effEffort, err = normalizeReasoningEffort(effEffort)
		if err != nil {
			return nil, err
		}
	}
	argv := make([]string, 0, len(p.Command)+2)
	hasPrompt := false
	promptIdx := -1
	usedEffortPlaceholder := false
	var dshPatchPath string
	for _, arg := range p.Command {
		sub := strings.ReplaceAll(arg, "{model}", effModel)
		if strings.Contains(sub, "{reasoning_effort}") {
			sub = strings.ReplaceAll(sub, "{reasoning_effort}", effEffort)
			usedEffortPlaceholder = true
		}
		if strings.Contains(sub, "{dsh_model_patch}") {
			if dshPatchPath == "" {
				var err error
				dshPatchPath, err = writeDSHModelPatch(effModel, effEffort)
				if err != nil {
					return nil, err
				}
			}
			sub = strings.ReplaceAll(sub, "{dsh_model_patch}", dshPatchPath)
			usedEffortPlaceholder = true
		}
		if strings.Contains(sub, "{prompt}") {
			sub = strings.ReplaceAll(sub, "{prompt}", prompt)
			hasPrompt = true
			if promptIdx < 0 {
				promptIdx = len(argv)
			}
		}
		argv = append(argv, sub)
	}
	if !hasPrompt {
		promptIdx = len(argv)
		argv = append(argv, prompt)
	}
	if effEffort != "" && !usedEffortPlaceholder {
		argv = applyBackendReasoningEffort(p.Backend, argv, effEffort, promptIdx)
	}
	return argv, nil
}

func applyBackendReasoningEffort(backend string, argv []string, effort string, promptIdx int) []string {
	insertAt := promptIdx
	if insertAt < 0 || insertAt > len(argv) {
		insertAt = len(argv)
	}
	switch strings.ToLower(strings.TrimSpace(backend)) {
	case "omp", "pi":
		for i := 0; i < len(argv); i++ {
			if strings.HasPrefix(argv[i], "--thinking=") {
				argv[i] = "--thinking=" + effort
				return argv
			}
			if argv[i] == "--thinking" && i+1 < len(argv) {
				argv[i+1] = effort
				return argv
			}
		}
		flag := "--thinking=" + effort
		out := make([]string, 0, len(argv)+1)
		out = append(out, argv[:insertAt]...)
		out = append(out, flag)
		out = append(out, argv[insertAt:]...)
		return out
	case "codex":
		for i := 0; i < len(argv)-1; i++ {
			if (argv[i] == "-c" || argv[i] == "--config") && strings.HasPrefix(argv[i+1], "model_reasoning_effort=") {
				argv[i+1] = "model_reasoning_effort=" + effort
				return argv
			}
		}
		out := make([]string, 0, len(argv)+2)
		out = append(out, argv[:insertAt]...)
		out = append(out, "-c", "model_reasoning_effort="+effort)
		out = append(out, argv[insertAt:]...)
		return out
	default:
		return argv
	}
}

// profileByName looks up a profile by name. Returns nil if not found.
func (s *server) profileByName(name string) (*profile, bool) {
	if s.profiles == nil {
		return nil, false
	}
	s.profiles.mu.RLock()
	defer s.profiles.mu.RUnlock()
	p, ok := s.profiles.profiles[name]
	if !ok {
		return nil, false
	}
	cp := *p
	return &cp, true
}

// profileList returns all profiles in insertion order.
func (s *server) profileList() []*profile {
	if s.profiles == nil {
		return nil
	}
	s.profiles.mu.RLock()
	defer s.profiles.mu.RUnlock()
	out := make([]*profile, 0, len(s.profiles.order))
	for _, name := range s.profiles.order {
		if p, ok := s.profiles.profiles[name]; ok {
			cp := *p
			out = append(out, &cp)
		}
	}
	return out
}

var (
	backendAvailMu    sync.Mutex
	backendAvailCache = map[string]backendAvailEntry{}
)

type backendAvailEntry struct {
	ok        bool
	checkedAt time.Time
}

const backendAvailTTL = 60 * time.Second

// backendAvailable checks whether the backend executable for a profile can be
// found on PATH. Results are cached briefly so /ui/api/state polling does not
// scan PATH on every 5s tick.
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

	now := time.Now()
	backendAvailMu.Lock()
	if e, ok := backendAvailCache[cmd0]; ok && now.Sub(e.checkedAt) < backendAvailTTL {
		backendAvailMu.Unlock()
		return e.ok
	}
	backendAvailMu.Unlock()

	_, err := exec.LookPath(cmd0)
	ok := err == nil
	backendAvailMu.Lock()
	backendAvailCache[cmd0] = backendAvailEntry{ok: ok, checkedAt: now}
	backendAvailMu.Unlock()
	return ok
}
