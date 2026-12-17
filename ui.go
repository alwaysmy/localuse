package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// localUI is the operator console. It is served on the loopback interface only
// and is never reachable through the tunnel: handleUI rejects any request that
// carries a proxy header or a non-loopback Host.
type localUI struct {
	server     *server
	tunnels    *tunnelManager
	version    string
	listenAddr string
	tunnelKind string
	tray       bool
}

func (u *localUI) register(mux *http.ServeMux) {
	mux.HandleFunc("/ui", u.handleUI)
	mux.HandleFunc("/ui/api/state", u.handleState)
	mux.HandleFunc("/ui/api/tunnel/enable", u.handleTunnel(true))
	mux.HandleFunc("/ui/api/tunnel/disable", u.handleTunnel(false))
	mux.HandleFunc("/ui/api/jobs", u.handleJobs)
	mux.HandleFunc("/ui/api/jobs/cancel", u.handleJobCancel)
	mux.HandleFunc("/ui/api/jobs/cancel-all", u.handleJobCancelAll)
	mux.HandleFunc("/ui/api/workspaces/add", u.handleWorkspaceAdd)
	mux.HandleFunc("/ui/api/workspaces/remove", u.handleWorkspaceRemove)
	mux.HandleFunc("/ui/api/pick-folder", u.handlePickFolder)
	mux.HandleFunc("/ui/api/magpie/models", u.handleMagpieModels)
	mux.HandleFunc("/ui/api/profiles/save", u.handleProfileSave)
	mux.HandleFunc("/ui/api/profiles/delete", u.handleProfileDelete)
	mux.HandleFunc("/ui/api/settings", u.handleSettings)
	mux.HandleFunc("/ui/api/autostart", u.handleAutostart)
	mux.HandleFunc("/ui/api/endpoint", u.handleEndpoint)
	mux.HandleFunc("/ui/api/key/rotate", u.handleRotateKey)
	mux.HandleFunc("/ui/api/oauth/pairing", u.handleOAuthPairing)
	mux.HandleFunc("/ui/api/oauth/pairing-window", u.handleOAuthPairingWindow)
	mux.HandleFunc("/ui/api/oauth/grants", u.handleOAuthGrants)
	mux.HandleFunc("/ui/api/oauth/grant-ttl", u.handleOAuthGrantTTL)
	mux.HandleFunc("/ui/api/oauth/clients", u.handleOAuthClients)
	mux.HandleFunc("/ui/api/oauth/revoke", u.handleOAuthRevoke)
}

type uiProfile struct {
	Name            string   `json:"name"`
	Backend         string   `json:"backend"`
	Model           string   `json:"model"`
	ReasoningEffort string   `json:"reasoning_effort,omitempty"`
	Description     string   `json:"description"`
	Tags            []string `json:"tags"`
	Command         []string `json:"command"`
	Enabled         bool     `json:"enabled"`
	Available       bool     `json:"available"`
}

type uiMagpieSummary struct {
	URL       string `json:"url"`
	Connected bool   `json:"connected"`
	Total     int    `json:"total"`
	Error     string `json:"error,omitempty"`
}

type uiState struct {
	Name                     string             `json:"name"`
	Version                  string             `json:"version"`
	Uptime                   string             `json:"uptime"`
	ListenAddr               string             `json:"listen_addr"`
	Roots                    []string           `json:"roots"`
	Workspaces               []workspaceEntry   `json:"workspaces"`
	Shell                    string             `json:"shell"`
	Tools                    []uiTool           `json:"tools"`
	KeyMasked                string             `json:"key_masked"`
	Tunnel                   *tunnelStatus      `json:"tunnel,omitempty"`
	Jobs                     []jobSummary       `json:"jobs"`
	Profiles                 []string           `json:"profiles"`
	ProfileDetails           []uiProfile        `json:"profile_details"`
	Magpie                   *uiMagpieSummary   `json:"magpie,omitempty"`
	Settings                 map[string]bool    `json:"settings"`
	PromptPresets            []uiPromptPreset   `json:"prompt_presets"`
	CustomPrompt             string             `json:"custom_prompt"`
	Network                  networkConfig      `json:"network"`
	Media                    mediaConfig        `json:"media"`
	Integrations             integrationsConfig `json:"integrations"`
	EffectivePublicURL       string             `json:"effective_public_url"`
	EffectiveBlobURL         string             `json:"effective_blob_url"`
	CardTools                []string           `json:"card_tools"`
	OAuthEndpoint            string             `json:"oauth_endpoint"`
	OAuthDefaultGrantTTLDays int                `json:"oauth_default_grant_ttl_days"`
	PairingWindow            *uiPairingWindow   `json:"pairing_window,omitempty"`
	AutostartSupported       bool               `json:"autostart_supported"`
}

type uiPairingWindow struct {
	Open         bool   `json:"open"`
	RemainingSec int    `json:"remaining_sec"`
	Until        string `json:"until,omitempty"`
}

type uiTool struct {
	Name        string `json:"name"`
	ReadOnly    bool   `json:"read_only"`
	Destructive bool   `json:"destructive"`
	OpenWorld   bool   `json:"open_world"`
	Card        bool   `json:"card"`
	Description string `json:"description"`
}

type jobSummary struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	Command   string `json:"command"`
	StartedAt string `json:"started_at"`
	ExitCode  *int   `json:"exit_code,omitempty"`
}

func (u *localUI) state() uiState {
	s := u.server
	autostartOn := false
	if autostartSupported() {
		if on, err := getAutostartEnabled(); err == nil {
			autostartOn = on
		}
	}
	pwOpen, pwUntil := s.pairingWindowStatus()
	pwRemain := 0
	pwUntilStr := ""
	if pwOpen {
		pwRemain = int(time.Until(pwUntil).Seconds())
		if pwRemain < 0 {
			pwRemain = 0
		}
		pwUntilStr = pwUntil.Format(time.RFC3339)
	}
	st := uiState{
		Name:       serverName,
		Version:    serverVersion,
		Uptime:     time.Since(s.started).Round(time.Second).String(),
		ListenAddr: u.listenAddr,
		Roots:      s.currentRoots(),
		Workspaces: s.workspaces.list(),
		Settings: map[string]bool{
			"heredoc_hint":              s.settings != nil && s.settings.heredocEnabled(),
			"redact_output":             s.settings == nil || s.settings.redactEnabled(),
			"allow_external_paths":      s.settings != nil && s.settings.allowExternalPathsEnabled(),
			"allow_agent_add_workspace": s.settings == nil || s.settings.allowAgentAddWorkspaceEnabled(),
			"allow_legacy_url_key":      s.settings == nil || s.settings.allowLegacyURLKeyEnabled(),
			"require_pairing_window":    s.settings == nil || s.settings.requirePairingWindowEnabled(),
			"autostart":                 autostartOn,
		},
		PromptPresets:            s.settings.presetsList(),
		CustomPrompt:             s.settings.getCustomPrompt(),
		Network:                  s.settings.getNetwork(),
		Media:                    s.settings.getMedia(),
		Integrations:             s.settings.getIntegrations(),
		EffectivePublicURL:       s.publicBaseURL(),
		EffectiveBlobURL:         s.blobBaseURL(),
		CardTools:                s.settings.cardTools(),
		OAuthEndpoint:            s.oauthBaseURL(nil) + "/mcp",
		OAuthDefaultGrantTTLDays: s.settings.oauthDefaultGrantTTLDaysValue(),
		PairingWindow:            &uiPairingWindow{Open: pwOpen, RemainingSec: pwRemain, Until: pwUntilStr},
		AutostartSupported:       autostartSupported(),
		Shell:                    s.shell,
		KeyMasked:                maskKey(s.currentKey()),
	}
	for _, t := range s.currentTools() {
		st.Tools = append(st.Tools, uiTool{
			Name:        t.Name,
			ReadOnly:    t.ReadOnly,
			Destructive: t.Destructive,
			OpenWorld:   t.OpenWorld,
			Card:        t.Destructive && s.settings.cardsFor(t.Name),
			Description: firstSentence(t.describe(s)),
		})
	}
	sort.Slice(st.Tools, func(i, j int) bool { return st.Tools[i].Name < st.Tools[j].Name })
	if u.tunnels != nil {
		ts := u.tunnels.Status()
		st.Tunnel = &ts
	}
	st.Jobs = u.jobSummaries()
	for _, p := range s.profileList() {
		st.Profiles = append(st.Profiles, p.Name)
		st.ProfileDetails = append(st.ProfileDetails, uiProfile{
			Name:            p.Name,
			Backend:         p.Backend,
			Model:           p.Model,
			ReasoningEffort: p.ReasoningEffort,
			Description:     p.Description,
			Tags:            p.Tags,
			Command:         p.Command,
			Enabled:         p.isEnabled(),
			Available:       backendAvailable(p),
		})
	}
	if mp := s.currentMagpie(); mp != nil {
		cat := mp.Models(context.Background(), false)
		st.Magpie = &uiMagpieSummary{
			URL:       cat.URL,
			Connected: cat.Connected,
			Total:     cat.Total,
			Error:     cat.Error,
		}
	}
	return st
}

func (u *localUI) jobSummaries() []jobSummary {
	if u.server.jobs == nil {
		return nil
	}
	jobs := u.server.jobs.list()
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].StartedAt.After(jobs[j].StartedAt) })
	out := make([]jobSummary, 0, len(jobs))
	for _, j := range jobs {
		j.mu.Lock()
		js := jobSummary{
			ID:        j.ID,
			Status:    j.Status,
			Command:   truncate(j.Command, 120),
			StartedAt: j.StartedAt.Format("15:04:05"),
		}
		if !j.EndedAt.IsZero() {
			code := j.ExitCode
			js.ExitCode = &code
		}
		j.mu.Unlock()
		out = append(out, js)
	}
	return out
}

func maskKey(k string) string {
	if len(k) <= 8 {
		return "****"
	}
	return k[:4] + strings.Repeat("*", len(k)-8) + k[len(k)-4:]
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}

func firstSentence(s string) string {
	if i := strings.Index(s, ". "); i > 0 {
		return s[:i+1]
	}
	return s
}

// guardUI is the single gate for the console. isLoopbackRequest blocks tunnel
// traffic; localUIOnly additionally blocks cross-site requests from any page
// open in the user's own browser, which is otherwise enough to POST
// /ui/api/tunnel/enable with mode:"no-cors".
func guardUI(w http.ResponseWriter, r *http.Request) bool {
	if !isLoopbackRequest(r) {
		http.Error(w, "forbidden: the local console is loopback-only", http.StatusForbidden)
		return false
	}
	if !sameOriginUIRequest(r) {
		http.Error(w, "forbidden: cross-site request to the local console", http.StatusForbidden)
		return false
	}
	return true
}

// sameOriginUIRequest accepts a request only when the browser says it came from
// this page. A non-browser client may omit the headers entirely.
func sameOriginUIRequest(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		switch site {
		case "same-origin", "none":
		case "same-site", "cross-site":
			return false
		default:
			return false
		}
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		host := origin
		if i := strings.Index(host, "://"); i >= 0 {
			host = host[i+3:]
		}
		if host != r.Host {
			return false
		}
	}
	// Mutating calls also require the custom header, which a cross-origin
	// fetch cannot set without a CORS preflight this server never approves.
	if r.Method == http.MethodPost && r.Header.Get("X-Local-UI") != "1" {
		return false
	}
	return true
}

func (u *localUI) handleUI(w http.ResponseWriter, r *http.Request) {
	if !guardUI(w, r) {
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = uiTemplate.Execute(w, map[string]any{"name": serverName, "version": serverVersion})
}

func (u *localUI) handleState(w http.ResponseWriter, r *http.Request) {
	if !guardUI(w, r) {
		return
	}
	writeJSON(w, u.state())
}

func (u *localUI) handleJobs(w http.ResponseWriter, r *http.Request) {
	if !guardUI(w, r) {
		return
	}
	writeJSON(w, u.jobSummaries())
}

func (u *localUI) handleTunnel(enable bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !guardUI(w, r) {
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if u.tunnels == nil {
			http.Error(w, "no tunnel provider configured", http.StatusBadRequest)
			return
		}
		var err error
		if enable {
			err = u.tunnels.Enable()
		} else {
			err = u.tunnels.Disable()
		}
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "state": u.state()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "state": u.state()})
	}
}

type workspaceRequest struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

func (u *localUI) handleWorkspaceAdd(w http.ResponseWriter, r *http.Request) {
	if !guardUI(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req workspaceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "invalid JSON: " + err.Error()})
		return
	}
	entry, err := u.server.workspaces.add(req.Name, req.Path)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "added": entry, "state": u.state()})
}

func (u *localUI) handleWorkspaceRemove(w http.ResponseWriter, r *http.Request) {
	if !guardUI(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req workspaceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "invalid JSON: " + err.Error()})
		return
	}
	if err := u.server.workspaces.remove(req.Name); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "state": u.state()})
}

func (u *localUI) handleSettings(w http.ResponseWriter, r *http.Request) {
	if !guardUI(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ApprovalCards            *[]string           `json:"approval_cards"`
		HeredocHint              *bool               `json:"heredoc_hint"`
		RedactOutput             *bool               `json:"redact_output"`
		AllowExternalPaths       *bool               `json:"allow_external_paths"`
		AllowAgentAddWorkspace   *bool               `json:"allow_agent_add_workspace"`
		AllowLegacyURLKey        *bool               `json:"allow_legacy_url_key"`
		RequirePairingWindow     *bool               `json:"require_pairing_window"`
		OAuthDefaultGrantTTLDays *int                `json:"oauth_default_grant_ttl_days"`
		Autostart                *bool               `json:"autostart"`
		PromptPresets            *map[string]bool    `json:"prompt_presets"`
		CustomPrompt             *string             `json:"custom_prompt"`
		Network                  *networkConfig      `json:"network"`
		Media                    *mediaConfig        `json:"media"`
		Integrations             *integrationsConfig `json:"integrations"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "invalid JSON: " + err.Error()})
		return
	}
	if req.ApprovalCards != nil {
		if err := u.server.settings.setCards(*req.ApprovalCards); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
	}
	if req.HeredocHint != nil {
		if err := u.server.settings.setHeredoc(*req.HeredocHint); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
	}
	if req.PromptPresets != nil {
		if err := u.server.settings.setPresets(*req.PromptPresets); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
	}
	if req.CustomPrompt != nil {
		if err := u.server.settings.setCustomPrompt(*req.CustomPrompt); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
	}
	if req.RedactOutput != nil {
		if err := u.server.settings.setRedact(*req.RedactOutput); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
	}
	if req.AllowExternalPaths != nil {
		if err := u.server.settings.setAllowExternalPaths(*req.AllowExternalPaths); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
	}
	if req.AllowAgentAddWorkspace != nil {
		if err := u.server.settings.setAllowAgentAddWorkspace(*req.AllowAgentAddWorkspace); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
	}
	if req.AllowLegacyURLKey != nil {
		if err := u.server.settings.setAllowLegacyURLKey(*req.AllowLegacyURLKey); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
	}
	if req.RequirePairingWindow != nil {
		if err := u.server.settings.setRequirePairingWindow(*req.RequirePairingWindow); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		if *req.RequirePairingWindow {
			u.server.closePairingWindow()
		}
	}
	if req.OAuthDefaultGrantTTLDays != nil {
		if err := u.server.settings.setOAuthDefaultGrantTTLDays(*req.OAuthDefaultGrantTTLDays); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
	}
	if req.Autostart != nil {
		if err := setAutostartEnabled(*req.Autostart, u.listenAddr, u.tunnelKind, u.server.currentRoots(), u.tray); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error(), "state": u.state()})
			return
		}
	}
	if req.Network != nil {
		if err := u.server.settings.setNetwork(*req.Network); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
	}
	if req.Media != nil {
		if err := u.server.settings.setMedia(*req.Media); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
	}
	if req.Integrations != nil {
		if err := u.server.settings.setIntegrations(*req.Integrations); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		u.server.applyIntegrations(u.server.settings.getIntegrations())
	}
	writeJSON(w, map[string]any{"ok": true, "state": u.state()})
}

func (u *localUI) handleAutostart(w http.ResponseWriter, r *http.Request) {
	if !guardUI(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		if !autostartSupported() {
			writeJSON(w, map[string]any{"ok": true, "supported": false, "enabled": false})
			return
		}
		enabled, err := getAutostartEnabled()
		if err != nil {
			writeJSON(w, map[string]any{"ok": false, "supported": true, "error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true, "supported": true, "enabled": enabled})
	case http.MethodPost:
		var req struct {
			Enabled bool `json:"enabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": "invalid JSON: " + err.Error()})
			return
		}
		if err := setAutostartEnabled(req.Enabled, u.listenAddr, u.tunnelKind, u.server.currentRoots(), u.tray); err != nil {
			writeJSON(w, map[string]any{"ok": false, "supported": autostartSupported(), "error": err.Error(), "state": u.state()})
			return
		}
		enabled, _ := getAutostartEnabled()
		writeJSON(w, map[string]any{"ok": true, "supported": autostartSupported(), "enabled": enabled, "state": u.state()})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (u *localUI) handleJobCancel(w http.ResponseWriter, r *http.Request) {
	if !guardUI(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "invalid JSON: " + err.Error()})
		return
	}
	j, ok := u.server.jobs.get(req.ID)
	if !ok {
		writeJSON(w, map[string]any{"ok": false, "error": "unknown job " + req.ID})
		return
	}
	previous, err := u.server.cancelJob(j)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	msg := "cancelled"
	if previous != "" {
		msg = "already " + previous
	}
	writeJSON(w, map[string]any{"ok": true, "message": msg, "jobs": u.jobSummaries()})
}

func (u *localUI) handleJobCancelAll(w http.ResponseWriter, r *http.Request) {
	if !guardUI(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	stopped := u.server.cancelAllRunning()
	writeJSON(w, map[string]any{
		"ok":      true,
		"stopped": stopped,
		"message": fmt.Sprintf("stopped %d running job(s)", stopped),
		"jobs":    u.jobSummaries(),
	})
}

// handleRotateKey issues a new URL key. Every registered client stops working,
// which is exactly what you want when a URL leaked.
func (u *localUI) handleRotateKey(w http.ResponseWriter, r *http.Request) {
	if !guardUI(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, err := u.server.rotateKey(); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "state": u.state()})
}

// handleEndpoint returns the URLs the operator needs to paste into a client. The
// key is included because that is the whole credential; this endpoint is only
// reachable from loopback.
func (u *localUI) handleEndpoint(w http.ResponseWriter, r *http.Request) {
	if !guardUI(w, r) {
		return
	}
	legacyOn := u.server.settings == nil || u.server.settings.allowLegacyURLKeyEnabled()
	local := ""
	public := ""
	if legacyOn {
		key := u.server.currentKey()
		local = fmt.Sprintf("http://%s/mcp/%s", u.listenAddr, key)
		if pub := u.server.publicBaseURL(); pub != "" {
			public = pub + "/mcp/" + key
		}
	}
	writeJSON(w, map[string]any{
		"local":                local,
		"public":               public,
		"oauth":                u.server.oauthBaseURL(nil) + "/mcp",
		"allow_legacy_url_key": legacyOn,
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// whereKeyDoc is only used to render a hint in the UI.
func (u *localUI) keyHint() string {
	if u.server.keyPath == "" {
		return ""
	}
	return filepath.Base(u.server.keyPath) + " (full key is never shown here)"
}

var _ = os.Getenv

func (u *localUI) handlePickFolder(w http.ResponseWriter, r *http.Request) {
	if !guardUI(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		InitialDir string `json:"initial_dir"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	dir, err := pickFolderDialog(r.Context(), req.InitialDir)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if dir == "" {
		writeJSON(w, map[string]any{"ok": true, "cancelled": true})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "path": dir})
}

func (u *localUI) handleMagpieModels(w http.ResponseWriter, r *http.Request) {
	if !guardUI(w, r) {
		return
	}
	mp := u.server.currentMagpie()
	if mp == nil {
		writeJSON(w, magpieCatalog{Connected: false, Error: "magpie integration disabled"})
		return
	}
	refresh := r.URL.Query().Get("refresh") == "1"
	cat := mp.Models(r.Context(), refresh)
	writeJSON(w, cat)
}

func (u *localUI) handleProfileSave(w http.ResponseWriter, r *http.Request) {
	if !guardUI(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if u.server.profiles == nil {
		writeJSON(w, map[string]any{"ok": false, "error": "profile store unavailable"})
		return
	}
	var req struct {
		Name            string   `json:"name"`
		Backend         string   `json:"backend"`
		Model           string   `json:"model"`
		ReasoningEffort *string  `json:"reasoning_effort"`
		Description     *string  `json:"description"`
		Tags            []string `json:"tags"`
		Command         []string `json:"command"`
		Enabled         *bool    `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "invalid JSON: " + err.Error()})
		return
	}
	// Preserve existing command/tags/description/reasoning_effort when only toggling enabled or changing default model.
	desc := ""
	if req.Description != nil {
		desc = strings.TrimSpace(*req.Description)
	}
	effort := ""
	if req.ReasoningEffort != nil {
		effort = strings.TrimSpace(*req.ReasoningEffort)
	}
	if existing, ok := u.server.profileByName(strings.TrimSpace(req.Name)); ok {
		if strings.TrimSpace(req.Backend) == "" {
			req.Backend = existing.Backend
		}
		if len(req.Command) == 0 {
			req.Command = existing.Command
		}
		if req.Tags == nil {
			req.Tags = existing.Tags
		}
		if req.Description == nil {
			desc = existing.Description
		}
		if req.Model == "" {
			req.Model = existing.Model
		}
		if req.ReasoningEffort == nil {
			effort = existing.ReasoningEffort
		}
		if req.Enabled == nil {
			en := existing.isEnabled()
			req.Enabled = &en
		}
	}
	p := profile{
		Name:            req.Name,
		Backend:         req.Backend,
		Model:           req.Model,
		ReasoningEffort: effort,
		Description:     desc,
		Tags:            req.Tags,
		Command:         req.Command,
		Enabled:         req.Enabled,
	}
	if err := u.server.profiles.upsert(p); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "state": u.state()})
}

func (u *localUI) handleProfileDelete(w http.ResponseWriter, r *http.Request) {
	if !guardUI(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if u.server.profiles == nil {
		writeJSON(w, map[string]any{"ok": false, "error": "profile store unavailable"})
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "invalid JSON: " + err.Error()})
		return
	}
	if err := u.server.profiles.remove(req.Name); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "state": u.state()})
}
