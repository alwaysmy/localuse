package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
)

// runtimeSettings are the operator switches the local console can flip live.
// They are persisted to a JSON file so a restart does not undo them.
type runtimeSettings struct {
	mu    sync.RWMutex
	cards map[string]bool // tool names that should advertise destructiveHint
	file  string

	heredoc atomic.Bool
	// redactOutput masks credential-shaped strings in tool results before they
	// leave the machine. Off means the model sees raw file content.
	redactOutput atomic.Bool
}

// cardWildcard turns every destructive tool's card on.
const cardWildcard = "*"

func newRuntimeSettings(file string) *runtimeSettings {
	return &runtimeSettings{cards: map[string]bool{}, file: file}
}

type settingsDocument struct {
	ApprovalCards []string `json:"approval_cards"`
	HeredocHint   *bool    `json:"heredoc_hint,omitempty"`
	RedactOutput  *bool    `json:"redact_output,omitempty"`
}

// loadSettings reads the persisted switches, falling back to the given seed when
// the file does not exist yet (first run).
func loadSettings(path string, seedCards []string, seedHeredoc, seedRedact bool) (*runtimeSettings, error) {
	rs := newRuntimeSettings(path)
	rs.heredoc.Store(seedHeredoc)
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
		rs.heredoc.Store(*doc.HeredocHint)
	}
	if doc.RedactOutput != nil {
		rs.redactOutput.Store(*doc.RedactOutput)
	}
	return rs, nil
}

func (rs *runtimeSettings) save() error {
	if rs == nil || rs.file == "" {
		return nil
	}
	doc := settingsDocument{
		ApprovalCards: rs.cardTools(),
		HeredocHint:   boolPtr(rs.heredoc.Load()),
		RedactOutput:  boolPtr(rs.redactOutput.Load()),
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

func (rs *runtimeSettings) heredocEnabled() bool {
	return rs != nil && rs.heredoc.Load()
}

func (rs *runtimeSettings) setHeredoc(on bool) error {
	if rs == nil {
		return nil
	}
	prev := rs.heredoc.Load()
	rs.heredoc.Store(on)
	if err := rs.save(); err != nil {
		rs.heredoc.Store(prev)
		return err
	}
	return nil
}

// heredocRule is the instruction text added when the hint is on. The rule exists
// because bash-style `<<'EOF'` is a syntax error in PowerShell, and PowerShell
// here-strings require the opening token alone on its line and the closing token
// at column zero — both are frequent model mistakes that are easier to avoid than
// to repair.
const heredocRule = `
- Never write multi-line scripts inline with a heredoc: bash ` + "`<<'EOF'`" + ` is a syntax error in pwsh, and PowerShell here-strings (@"..."@ / @'...'@) require the opening token alone on its line and the closing token at column zero. Instead create the file with apply_patch(create: true) and then run it. If a here-string is unavoidable, use @' (single quotes) on its own line and put '@ at column zero.`

const heredocShellNote = ` Do not pass multi-line scripts inline (no ` + "`<<'EOF'`" + `, avoid here-strings): write the script with apply_patch first, then run it. If you must use a PowerShell here-string, use @' on its own line and '@ at column zero.`
