package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

type promptPreset struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Instruction string `json:"instruction"`
	DefaultOn   bool   `json:"default_on"`
}

type uiPromptPreset struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Enabled     bool   `json:"enabled"`
}

// builtinPromptPresets are operator-toggleable instruction snippets appended to
// MCP initialize instructions (and for "heredoc", to shell tool descriptions).
var builtinPromptPresets = []promptPreset{
	{
		ID:          "heredoc",
		Title:       "Heredoc / here-string guard",
		Description: "Tell the model to write multi-line scripts via apply_patch instead of bash heredocs or fragile PowerShell here-strings.",
		Instruction: heredocRule,
		DefaultOn:   true,
	},
	{
		ID:          "prefer_omp",
		Title:       "Prefer omp subagent",
		Description: "Instruct the model to prioritize omp profiles over pi/opencode when delegating local subagent tasks.",
		Instruction: "\n- When delegating tasks to a local subagent via job_start(profile=...), prefer omp profiles over pi or opencode unless the user specifies otherwise.",
		DefaultOn:   false,
	},
	{
		ID:          "verify_before_report",
		Title:       "Verify builds/tests before reporting",
		Description: "Remind the model to run relevant build/test commands and report exact exit codes before claiming completion.",
		Instruction: "\n- Always run the relevant build/test suite after code edits and include exact exit codes and failing log paths before reporting completion.",
		DefaultOn:   false,
	},
	{
		ID:          "concise_reports",
		Title:       "Concise status reporting",
		Description: "Keep progress updates brief and grounded in exact paths, counts, and command output without filler.",
		Instruction: "\n- Keep status updates concise and evidence-backed: cite exact file paths, counts, and command output without filler narration.",
		DefaultOn:   false,
	},
}

// runtimeSettings are the operator switches the local console can flip live.
// They are persisted to a JSON file so a restart does not undo them.
type runtimeSettings struct {
	mu           sync.RWMutex
	cards        map[string]bool // tool names that should advertise destructiveHint
	presets      map[string]bool // enabled preset prompt IDs
	customPrompt string
	file         string

	// redactOutput masks credential-shaped strings in tool results before they
	// leave the machine. Off means the model sees raw file content.
	redactOutput atomic.Bool
}

// cardWildcard turns every destructive tool's card on.
const cardWildcard = "*"

func newRuntimeSettings(file string) *runtimeSettings {
	presets := make(map[string]bool, len(builtinPromptPresets))
	for _, p := range builtinPromptPresets {
		presets[p.ID] = p.DefaultOn
	}
	return &runtimeSettings{
		cards:   map[string]bool{},
		presets: presets,
		file:    file,
	}
}

type settingsDocument struct {
	ApprovalCards []string        `json:"approval_cards"`
	HeredocHint   *bool           `json:"heredoc_hint,omitempty"`
	RedactOutput  *bool           `json:"redact_output,omitempty"`
	PromptPresets map[string]bool `json:"prompt_presets,omitempty"`
	CustomPrompt  string          `json:"custom_prompt,omitempty"`
}

// loadSettings reads the persisted switches, falling back to the given seed when
// the file does not exist yet (first run).
func loadSettings(path string, seedCards []string, seedHeredoc, seedRedact bool) (*runtimeSettings, error) {
	rs := newRuntimeSettings(path)
	rs.presets["heredoc"] = seedHeredoc
	rs.redactOutput.Store(seedRedact)

	raw, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, err
		}
		for _, name := range seedCards {
			if name != "" {
				rs.cards[name] = true
			}
		}
		if saveErr := rs.save(); saveErr != nil {
			return rs, saveErr
		}
		return rs, nil
	}

	var doc settingsDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	for _, name := range doc.ApprovalCards {
		if name != "" {
			rs.cards[name] = true
		}
	}
	if doc.HeredocHint != nil {
		rs.presets["heredoc"] = *doc.HeredocHint
	}
	for id, on := range doc.PromptPresets {
		if isKnownPreset(id) {
			rs.presets[id] = on
		}
	}
	rs.customPrompt = doc.CustomPrompt
	if doc.RedactOutput != nil {
		rs.redactOutput.Store(*doc.RedactOutput)
	}
	return rs, nil
}

func isKnownPreset(id string) bool {
	for _, p := range builtinPromptPresets {
		if p.ID == id {
			return true
		}
	}
	return false
}

func (rs *runtimeSettings) save() error {
	if rs == nil || rs.file == "" {
		return nil
	}
	rs.mu.RLock()
	presetsCopy := make(map[string]bool, len(rs.presets))
	for k, v := range rs.presets {
		presetsCopy[k] = v
	}
	custom := rs.customPrompt
	rs.mu.RUnlock()

	doc := settingsDocument{
		ApprovalCards: rs.cardTools(),
		HeredocHint:   boolPtr(presetsCopy["heredoc"]),
		RedactOutput:  boolPtr(rs.redactOutput.Load()),
		PromptPresets: presetsCopy,
		CustomPrompt:  custom,
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(rs.file), 0o700); err != nil {
		return err
	}
	tmp := rs.file + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, rs.file)
}

func boolPtr(v bool) *bool { return &v }

// cardsFor reports whether this tool should advertise destructiveHint.
func (rs *runtimeSettings) cardsFor(tool string) bool {
	if rs == nil {
		return false
	}
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	return rs.cards[cardWildcard] || rs.cards[tool]
}

// cardTools lists the tools with a card, sorted; the wildcard is included as-is.
func (rs *runtimeSettings) cardTools() []string {
	if rs == nil {
		return nil
	}
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	out := make([]string, 0, len(rs.cards))
	for name := range rs.cards {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// setCards replaces the set wholesale, which is what the console sends.
func (rs *runtimeSettings) setCards(names []string) error {
	if rs == nil {
		return nil
	}
	next := make(map[string]bool, len(names))
	for _, name := range names {
		if name != "" {
			next[name] = true
		}
	}
	rs.mu.Lock()
	prev := rs.cards
	rs.cards = next
	rs.mu.Unlock()
	if err := rs.save(); err != nil {
		rs.mu.Lock()
		rs.cards = prev
		rs.mu.Unlock()
		return err
	}
	return nil
}

func (rs *runtimeSettings) redactEnabled() bool {
	return rs == nil || rs.redactOutput.Load()
}

func (rs *runtimeSettings) setRedact(on bool) error {
	if rs == nil {
		return nil
	}
	prev := rs.redactOutput.Load()
	rs.redactOutput.Store(on)
	if err := rs.save(); err != nil {
		rs.redactOutput.Store(prev)
		return err
	}
	return nil
}

func (rs *runtimeSettings) presetEnabled(id string) bool {
	if rs == nil {
		return false
	}
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	return rs.presets[id]
}

func (rs *runtimeSettings) presetsList() []uiPromptPreset {
	out := make([]uiPromptPreset, 0, len(builtinPromptPresets))
	for _, p := range builtinPromptPresets {
		out = append(out, uiPromptPreset{
			ID:          p.ID,
			Title:       p.Title,
			Description: p.Description,
			Enabled:     rs.presetEnabled(p.ID),
		})
	}
	return out
}

func (rs *runtimeSettings) setPresets(updates map[string]bool) error {
	if rs == nil {
		return nil
	}
	rs.mu.Lock()
	prev := make(map[string]bool, len(rs.presets))
	for k, v := range rs.presets {
		prev[k] = v
	}
	for id, on := range updates {
		if isKnownPreset(id) {
			rs.presets[id] = on
		}
	}
	rs.mu.Unlock()
	if err := rs.save(); err != nil {
		rs.mu.Lock()
		rs.presets = prev
		rs.mu.Unlock()
		return err
	}
	return nil
}

func (rs *runtimeSettings) getCustomPrompt() string {
	if rs == nil {
		return ""
	}
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	return rs.customPrompt
}

func (rs *runtimeSettings) setCustomPrompt(text string) error {
	if rs == nil {
		return nil
	}
	rs.mu.Lock()
	prev := rs.customPrompt
	rs.customPrompt = text
	rs.mu.Unlock()
	if err := rs.save(); err != nil {
		rs.mu.Lock()
		rs.customPrompt = prev
		rs.mu.Unlock()
		return err
	}
	return nil
}

func (rs *runtimeSettings) heredocEnabled() bool {
	return rs.presetEnabled("heredoc")
}

func (rs *runtimeSettings) setHeredoc(on bool) error {
	return rs.setPresets(map[string]bool{"heredoc": on})
}

// extraInstructions returns the concatenated enabled preset instructions plus
// any user-edited custom prompt.
func (rs *runtimeSettings) extraInstructions() string {
	if rs == nil {
		return ""
	}
	var b strings.Builder
	rs.mu.RLock()
	for _, p := range builtinPromptPresets {
		if rs.presets[p.ID] {
			b.WriteString(p.Instruction)
		}
	}
	custom := strings.TrimSpace(rs.customPrompt)
	rs.mu.RUnlock()
	if custom != "" {
		b.WriteString("\n\nUser custom instructions:\n")
		b.WriteString(custom)
	}
	return b.String()
}

// heredocRule is the instruction text added when the hint is on. The rule exists
// because bash-style `<<'EOF'` is a syntax error in PowerShell, and PowerShell
// here-strings require the opening token alone on its line and the closing token
// at column zero — both are frequent model mistakes that are easier to avoid than
// to repair.
const heredocRule = `
- Never write multi-line scripts inline with a heredoc: bash ` + "`<<'EOF'`" + ` is a syntax error in pwsh, and PowerShell here-strings (@"..."@ / @'...'@) require the opening token alone on its line and the closing token at column zero. Instead create the file with apply_patch(create: true) and then run it. If a here-string is unavoidable, use @' (single quotes) on its own line and put '@ at column zero.`

const heredocShellNote = ` Do not pass multi-line scripts inline (no ` + "`<<'EOF'`" + `, avoid here-strings): write the script with apply_patch first, then run it. If you must use a PowerShell here-string, use @' on its own line and '@ at column zero.`
