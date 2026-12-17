package main

import (
	"encoding/json"
	"fmt"
	"net/url"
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
		ID:          "hide_gui_subprocesses",
		Title:       "Hide batch GUI subprocesses",
		Description: "Remind the model to launch GUI-subsystem executables (e.g. LTspice -b -Run) with hidden-window flags so they do not steal Windows foreground focus or switch IME state.",
		Instruction: "\n- When launching GUI-subsystem executables in batch/headless mode (such as LTspice.exe -b -Run), always hide their window so they do not steal Windows foreground focus or switch the user's IME: in Python pass startupinfo=STARTUPINFO(dwFlags=STARTF_USESHOWWINDOW, wShowWindow=SW_HIDE) and creationflags=CREATE_NO_WINDOW; in PowerShell use Start-Process -WindowStyle Hidden -Wait.",
		DefaultOn:   true,
	},
	{
		ID:          "prefer_omp",
		Title:       "Prefer omp subagent",
		Description: "Instruct the model to prioritize omp profiles over pi/opencode when delegating local subagent tasks.",
		Instruction: "\n- When delegating tasks to a local subagent via shell(profile=...), prefer omp profiles over pi or opencode unless the user specifies otherwise.",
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

type networkConfig struct {
	PublicMode      string `json:"public_mode"`
	CustomPublicURL string `json:"custom_public_url,omitempty"`
}

type mediaConfig struct {
	BlobPublicURL  string `json:"blob_public_url,omitempty"`
	BlobTTLSec     int    `json:"blob_ttl_sec"`
	BlobMaxUses    int    `json:"blob_max_uses"`
	InlineImageKiB int    `json:"inline_image_kib"`
}

func defaultNetworkConfig() networkConfig {
	return networkConfig{PublicMode: "tailscale"}
}

func defaultMediaConfig() mediaConfig {
	return mediaConfig{
		BlobTTLSec:     int(defaultBlobTTL.Seconds()),
		BlobMaxUses:    defaultBlobMaxUses,
		InlineImageKiB: maxImageBudget >> 10,
	}
}

func normalizeNetworkConfig(c networkConfig) networkConfig {
	switch strings.ToLower(strings.TrimSpace(c.PublicMode)) {
	case "custom", "local", "tailscale":
		c.PublicMode = strings.ToLower(strings.TrimSpace(c.PublicMode))
	default:
		c.PublicMode = "tailscale"
	}
	c.CustomPublicURL = strings.TrimRight(strings.TrimSpace(c.CustomPublicURL), "/")
	return c
}

func normalizeMediaConfig(c mediaConfig) mediaConfig {
	c.BlobPublicURL = strings.TrimRight(strings.TrimSpace(c.BlobPublicURL), "/")
	if c.BlobTTLSec < 15 {
		c.BlobTTLSec = int(defaultBlobTTL.Seconds())
	}
	if c.BlobTTLSec > 600 {
		c.BlobTTLSec = 600
	}
	if c.BlobMaxUses < 1 {
		c.BlobMaxUses = defaultBlobMaxUses
	}
	if c.BlobMaxUses > 5 {
		c.BlobMaxUses = 5
	}
	if c.InlineImageKiB < 0 {
		c.InlineImageKiB = 0
	}
	if c.InlineImageKiB > 8192 {
		c.InlineImageKiB = 8192
	}
	return c
}

const defaultEverythingURL = "http://127.0.0.1:23333"

// integrationsConfig holds runtime-editable local service URLs. An empty URL
// explicitly disables that integration (e.g. hiding find_files when
// everything_url is empty).
type integrationsConfig struct {
	EverythingURL string `json:"everything_url"`
	MagpieURL     string `json:"magpie_url"`
}

func defaultIntegrationsConfig() integrationsConfig {
	return integrationsConfig{
		EverythingURL: defaultEverythingURL,
		MagpieURL:     defaultMagpieURL,
	}
}

func normalizeIntegrationsConfig(c integrationsConfig) integrationsConfig {
	c.EverythingURL = strings.TrimRight(strings.TrimSpace(c.EverythingURL), "/")
	c.MagpieURL = strings.TrimRight(strings.TrimSpace(c.MagpieURL), "/")
	return c
}

// runtimeSettings are the operator switches the local console can flip live.
// They are persisted to a JSON file so a restart does not undo them.
type runtimeSettings struct {
	mu              sync.RWMutex
	cards           map[string]bool // tool names that should advertise destructiveHint
	presets         map[string]bool // enabled preset prompt IDs
	customPrompt    string
	network         networkConfig
	media           mediaConfig
	integrations    integrationsConfig
	hasIntegrations bool
	file            string

	// redactOutput masks credential-shaped strings in tool results before they
	// leave the machine. Off means the model sees raw file content.
	redactOutput atomic.Bool

	// allowExternalPaths lets file/shell tools access absolute paths outside
	// configured workspaces (control files like secret.key/clients.json/.git
	// remain blocked). Off by default.
	allowExternalPaths atomic.Bool

	// allowAgentAddWorkspace lets the model register new workspaces via
	// workspace_info(add_path=..., add_name=...). On by default.
	allowAgentAddWorkspace atomic.Bool

	// allowLegacyURLKey permits legacy /mcp/<key> URL-key authentication
	// alongside OAuth 2.1 Bearer auth on /mcp. On by default for compatibility.
	allowLegacyURLKey atomic.Bool

	// requirePairingWindow locks public access to /oauth/register and
	// /oauth/authorize unless an operator explicitly opens a temporary pairing
	// window from /ui or the tray. Loopback requests remain unrestricted.
	requirePairingWindow atomic.Bool

	// oauthDefaultGrantTTLDays is the default refresh-token lifetime in days
	// for newly issued OAuth grants: 0 = unlimited (default), 1, 7, or 30.
	oauthDefaultGrantTTLDays atomic.Int64
}

// cardWildcard turns every destructive tool's card on.
const cardWildcard = "*"

func newRuntimeSettings(file string) *runtimeSettings {
	presets := make(map[string]bool, len(builtinPromptPresets))
	for _, p := range builtinPromptPresets {
		presets[p.ID] = p.DefaultOn
	}
	rs := &runtimeSettings{
		cards:        map[string]bool{},
		presets:      presets,
		network:      defaultNetworkConfig(),
		media:        defaultMediaConfig(),
		integrations: defaultIntegrationsConfig(),
		file:         file,
	}
	rs.allowAgentAddWorkspace.Store(true)
	rs.allowLegacyURLKey.Store(true)
	rs.requirePairingWindow.Store(true)
	rs.oauthDefaultGrantTTLDays.Store(0)
	return rs
}

type settingsDocument struct {
	ApprovalCards            []string            `json:"approval_cards"`
	HeredocHint              *bool               `json:"heredoc_hint,omitempty"`
	RedactOutput             *bool               `json:"redact_output,omitempty"`
	AllowExternalPaths       *bool               `json:"allow_external_paths,omitempty"`
	AllowAgentAddWorkspace   *bool               `json:"allow_agent_add_workspace,omitempty"`
	AllowLegacyURLKey        *bool               `json:"allow_legacy_url_key,omitempty"`
	RequirePairingWindow     *bool               `json:"require_pairing_window,omitempty"`
	OAuthDefaultGrantTTLDays *int                `json:"oauth_default_grant_ttl_days,omitempty"`
	PromptPresets            map[string]bool     `json:"prompt_presets,omitempty"`
	CustomPrompt             string              `json:"custom_prompt,omitempty"`
	Network                  *networkConfig      `json:"network,omitempty"`
	Media                    *mediaConfig        `json:"media,omitempty"`
	Integrations             *integrationsConfig `json:"integrations,omitempty"`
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
	if doc.AllowExternalPaths != nil {
		rs.allowExternalPaths.Store(*doc.AllowExternalPaths)
	}
	if doc.AllowAgentAddWorkspace != nil {
		rs.allowAgentAddWorkspace.Store(*doc.AllowAgentAddWorkspace)
	}
	if doc.AllowLegacyURLKey != nil {
		rs.allowLegacyURLKey.Store(*doc.AllowLegacyURLKey)
	}
	if doc.RequirePairingWindow != nil {
		rs.requirePairingWindow.Store(*doc.RequirePairingWindow)
	}
	if doc.OAuthDefaultGrantTTLDays != nil && validOAuthGrantTTLDays(*doc.OAuthDefaultGrantTTLDays) {
		rs.oauthDefaultGrantTTLDays.Store(int64(*doc.OAuthDefaultGrantTTLDays))
	}
	if doc.Network != nil {
		rs.network = normalizeNetworkConfig(*doc.Network)
	}
	if doc.Media != nil {
		rs.media = normalizeMediaConfig(*doc.Media)
	}
	if doc.Integrations != nil {
		rs.integrations = normalizeIntegrationsConfig(*doc.Integrations)
		rs.hasIntegrations = true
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
	netCfg := rs.network
	mediaCfg := rs.media
	intCfg := rs.integrations
	hasInt := rs.hasIntegrations
	rs.mu.RUnlock()

	doc := settingsDocument{
		ApprovalCards:            rs.cardTools(),
		HeredocHint:              boolPtr(presetsCopy["heredoc"]),
		RedactOutput:             boolPtr(rs.redactOutput.Load()),
		AllowExternalPaths:       boolPtr(rs.allowExternalPaths.Load()),
		AllowAgentAddWorkspace:   boolPtr(rs.allowAgentAddWorkspace.Load()),
		AllowLegacyURLKey:        boolPtr(rs.allowLegacyURLKey.Load()),
		RequirePairingWindow:     boolPtr(rs.requirePairingWindow.Load()),
		OAuthDefaultGrantTTLDays: intPtr(int(rs.oauthDefaultGrantTTLDays.Load())),
		PromptPresets:            presetsCopy,
		CustomPrompt:             custom,
		Network:                  &netCfg,
		Media:                    &mediaCfg,
	}
	if hasInt {
		doc.Integrations = &intCfg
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

func (rs *runtimeSettings) allowExternalPathsEnabled() bool {
	if rs == nil {
		return false
	}
	return rs.allowExternalPaths.Load()
}

func (rs *runtimeSettings) setAllowExternalPaths(on bool) error {
	if rs == nil {
		return nil
	}
	prev := rs.allowExternalPaths.Swap(on)
	if err := rs.save(); err != nil {
		rs.allowExternalPaths.Store(prev)
		return err
	}
	return nil
}

func (rs *runtimeSettings) allowAgentAddWorkspaceEnabled() bool {
	if rs == nil {
		return true
	}
	return rs.allowAgentAddWorkspace.Load()
}

func (rs *runtimeSettings) setAllowAgentAddWorkspace(on bool) error {
	if rs == nil {
		return nil
	}
	prev := rs.allowAgentAddWorkspace.Swap(on)
	if err := rs.save(); err != nil {
		rs.allowAgentAddWorkspace.Store(prev)
		return err
	}
	return nil
}

func (rs *runtimeSettings) allowLegacyURLKeyEnabled() bool {
	if rs == nil {
		return true
	}
	return rs.allowLegacyURLKey.Load()
}

func (rs *runtimeSettings) setAllowLegacyURLKey(on bool) error {
	if rs == nil {
		return nil
	}
	prev := rs.allowLegacyURLKey.Swap(on)
	if err := rs.save(); err != nil {
		rs.allowLegacyURLKey.Store(prev)
		return err
	}
	return nil
}

func (rs *runtimeSettings) requirePairingWindowEnabled() bool {
	if rs == nil {
		return true
	}
	return rs.requirePairingWindow.Load()
}

func (rs *runtimeSettings) setRequirePairingWindow(on bool) error {
	if rs == nil {
		return nil
	}
	prev := rs.requirePairingWindow.Swap(on)
	if err := rs.save(); err != nil {
		rs.requirePairingWindow.Store(prev)
		return err
	}
	return nil
}

func (rs *runtimeSettings) oauthDefaultGrantTTLDaysValue() int {
	if rs == nil {
		return 0
	}
	return int(rs.oauthDefaultGrantTTLDays.Load())
}

func (rs *runtimeSettings) setOAuthDefaultGrantTTLDays(days int) error {
	if !validOAuthGrantTTLDays(days) {
		return fmt.Errorf("invalid oauth_default_grant_ttl_days %d (allowed: 0, 1, 7, 30)", days)
	}
	if rs == nil {
		return nil
	}
	prev := rs.oauthDefaultGrantTTLDays.Swap(int64(days))
	if err := rs.save(); err != nil {
		rs.oauthDefaultGrantTTLDays.Store(prev)
		return err
	}
	return nil
}

func boolPtr(v bool) *bool { return &v }
func intPtr(v int) *int    { return &v }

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

func validateOptionalHTTPURL(raw, field string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%s must be a valid http:// or https:// URL", field)
	}
	return nil
}

func (rs *runtimeSettings) getNetwork() networkConfig {
	if rs == nil {
		return defaultNetworkConfig()
	}
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	return rs.network
}

func (rs *runtimeSettings) setNetwork(c networkConfig) error {
	if rs == nil {
		return nil
	}
	c = normalizeNetworkConfig(c)
	if err := validateOptionalHTTPURL(c.CustomPublicURL, "custom_public_url"); err != nil {
		return err
	}
	rs.mu.Lock()
	prev := rs.network
	rs.network = c
	rs.mu.Unlock()
	if err := rs.save(); err != nil {
		rs.mu.Lock()
		rs.network = prev
		rs.mu.Unlock()
		return err
	}
	return nil
}

func (rs *runtimeSettings) getMedia() mediaConfig {
	if rs == nil {
		return defaultMediaConfig()
	}
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	return rs.media
}

func (rs *runtimeSettings) setMedia(c mediaConfig) error {
	if rs == nil {
		return nil
	}
	c = normalizeMediaConfig(c)
	if err := validateOptionalHTTPURL(c.BlobPublicURL, "blob_public_url"); err != nil {
		return err
	}
	rs.mu.Lock()
	prev := rs.media
	rs.media = c
	rs.mu.Unlock()
	if err := rs.save(); err != nil {
		rs.mu.Lock()
		rs.media = prev
		rs.mu.Unlock()
		return err
	}
	return nil
}

// seedIntegrations applies CLI flag defaults when settings.json does not yet
// contain an explicit integrations block. Once the user saves integrations via
// /ui, the persisted values take precedence across restarts (including empty
// strings that intentionally disable an integration).
func (rs *runtimeSettings) seedIntegrations(everythingURL, magpieURL string) {
	if rs == nil {
		return
	}
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.hasIntegrations {
		return
	}
	rs.integrations = normalizeIntegrationsConfig(integrationsConfig{
		EverythingURL: everythingURL,
		MagpieURL:     magpieURL,
	})
}

func (rs *runtimeSettings) getIntegrations() integrationsConfig {
	if rs == nil {
		return defaultIntegrationsConfig()
	}
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	return rs.integrations
}

func (rs *runtimeSettings) setIntegrations(c integrationsConfig) error {
	if rs == nil {
		return nil
	}
	c = normalizeIntegrationsConfig(c)
	if err := validateOptionalHTTPURL(c.EverythingURL, "everything_url"); err != nil {
		return err
	}
	if err := validateOptionalHTTPURL(c.MagpieURL, "magpie_url"); err != nil {
		return err
	}
	rs.mu.Lock()
	prev := rs.integrations
	prevHas := rs.hasIntegrations
	rs.integrations = c
	rs.hasIntegrations = true
	rs.mu.Unlock()
	if err := rs.save(); err != nil {
		rs.mu.Lock()
		rs.integrations = prev
		rs.hasIntegrations = prevHas
		rs.mu.Unlock()
		return err
	}
	return nil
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
