package main

import (
	"encoding/json"
	"fmt"
	"html/template"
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
	server  *server
	tunnels *tunnelManager
	version string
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
	mux.HandleFunc("/ui/api/settings", u.handleSettings)
}

type uiState struct {
	Name       string           `json:"name"`
	Version    string           `json:"version"`
	Uptime     string           `json:"uptime"`
	Roots      []string         `json:"roots"`
	Workspaces []workspaceEntry `json:"workspaces"`
	Shell      string           `json:"shell"`
	Tools      []uiTool         `json:"tools"`
	KeyMasked  string           `json:"key_masked"`
	Tunnel     *tunnelStatus    `json:"tunnel,omitempty"`
	Jobs       []jobSummary     `json:"jobs"`
	Profiles   []string         `json:"profiles"`
	Settings   map[string]bool  `json:"settings"`
	CardTools  []string         `json:"card_tools"`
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
	st := uiState{
		Name:       serverName,
		Version:    serverVersion,
		Uptime:     time.Since(s.started).Round(time.Second).String(),
		Roots:      s.currentRoots(),
		Workspaces: s.workspaces.list(),
		Settings: map[string]bool{
			"heredoc_hint":  s.settings != nil && s.settings.heredocEnabled(),
			"redact_output": s.settings == nil || s.settings.redactEnabled(),
		},
		CardTools: s.settings.cardTools(),
		Shell:     s.shell,
		KeyMasked: maskKey(s.key),
	}
	for _, t := range s.tools {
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
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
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
		ApprovalCards *[]string `json:"approval_cards"`
		HeredocHint   *bool     `json:"heredoc_hint"`
		RedactOutput  *bool     `json:"redact_output"`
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
	if req.RedactOutput != nil {
		if err := u.server.settings.setRedact(*req.RedactOutput); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
	}
	writeJSON(w, map[string]any{"ok": true, "state": u.state()})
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

var uiTemplate = template.Must(template.New("ui").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>{{.name}} console</title>
<style>
  /* Explicit colours: the in-app browser can render a dark canvas while the
     default text colour stays black, which makes the page look empty. */
  :root { color-scheme: light dark; --fg: #1b1b1b; --bg: #ffffff; --line: rgba(0,0,0,.14); }
  @media (prefers-color-scheme: dark) {
    :root { --fg: #e8e8e8; --bg: #17181a; --line: rgba(255,255,255,.16); }
  }
  html, body { background: var(--bg); color: var(--fg); }
  body { font: 14px/1.5 ui-sans-serif, system-ui, sans-serif; margin: 0 auto; padding: 24px; max-width: 1100px; }
  input, button, select { color: inherit; }
  input { background: transparent; border: 1px solid var(--line); }
  h1 { font-size: 18px; margin: 0 0 4px; }
  .muted { opacity: .65; }
  section { margin-top: 24px; }
  h2 { font-size: 13px; text-transform: uppercase; letter-spacing: .06em; opacity: .6; margin: 0 0 8px; }
  table { border-collapse: collapse; width: 100%; }
  th, td { text-align: left; padding: 6px 10px; border-bottom: 1px solid var(--line); vertical-align: top; }
  th { font-weight: 600; font-size: 12px; opacity: .7; }
  code { font-family: ui-monospace, Consolas, monospace; font-size: 12px; }
  .pill { display: inline-block; padding: 1px 8px; border-radius: 999px; font-size: 11px; border: 1px solid currentColor; }
  .ok { color: #1a8f4c; } .warn { color: #c2740b; } .bad { color: #c53030; }
  .row { display: flex; gap: 12px; flex-wrap: wrap; align-items: center; }
  button { font: inherit; padding: 6px 14px; border-radius: 8px; border: 1px solid var(--line); background: transparent; cursor: pointer; }
  button:disabled { opacity: .45; cursor: default; }
  #msg { min-height: 20px; font-size: 12px; }
  .kv { display: grid; grid-template-columns: max-content 1fr; gap: 2px 16px; }
  .kv div:nth-child(odd) { opacity: .6; }
</style>
</head>
<body>
<h1>{{.name}} <span class="muted">v{{.version}}</span></h1>
<div class="muted">Local console. Loopback only — not reachable through the tunnel.</div>

<section>
  <h2>Server</h2>
  <div class="kv" id="server"></div>
</section>

<section>
  <h2>Public access</h2>
  <div class="kv" id="tunnel"></div>
  <div class="row" style="margin-top:10px">
    <button id="btn-enable">Enable</button>
    <button id="btn-disable">Disable</button>
    <span id="msg"></span>
  </div>
</section>

<section>
  <h2>Workspaces</h2>
  <table id="workspaces"><thead><tr><th>Name</th><th>Path</th><th></th></tr></thead><tbody></tbody></table>
  <div class="row" style="margin-top:10px">
    <input id="ws-name" placeholder="name (optional)" style="padding:6px 10px;border-radius:8px;border:1px solid rgba(128,128,128,.5);background:transparent;color:inherit">
    <input id="ws-path" placeholder="D:\path	o\project" style="padding:6px 10px;border-radius:8px;border:1px solid rgba(128,128,128,.5);background:transparent;color:inherit;min-width:320px">
    <button id="btn-ws-add">Add</button>
    <span id="ws-msg"></span>
  </div>
</section>

<section>
  <h2>Model behaviour</h2>
  <div class="row">
    <label><input type="checkbox" id="opt-heredoc"> Heredoc hint</label>
    <label><input type="checkbox" id="opt-redact"> Redact credentials in tool output</label>
    <span class="muted">changes apply to the next request, no restart</span>
  </div>
</section>

<section>
  <h2>Tools</h2>
  <table id="tools"><thead><tr><th>Name</th><th>Hints</th><th>Allow card</th><th>Purpose</th></tr></thead><tbody></tbody></table>
  <div class="muted" style="margin-top:6px">Checking a destructive tool makes the client ask before running it. Read-only tools never ask.</div>
</section>

<section>
  <h2>Jobs</h2>
  <div class="row" style="margin-bottom:8px">
    <button id="btn-cancel-all">Stop all running jobs</button>
    <span id="jobs-msg"></span>
  </div>
  <table id="jobs"><thead><tr><th>Id</th><th>Status</th><th>Exit</th><th>Started</th><th>Command</th><th></th></tr></thead><tbody></tbody></table>
</section>

<script>
const $ = (id) => document.getElementById(id);
// Build DOM nodes instead of interpolating strings into innerHTML: job commands,
// tunnel output and file paths are attacker-influenced text.
function el(tag, text, cls) {
  const n = document.createElement(tag);
  if (text !== undefined && text !== null) n.textContent = String(text);
  if (cls) n.className = cls;
  return n;
}
function kv(target, rows) {
  target.replaceChildren();
  for (const [k, v, asHtml] of rows) {
    target.appendChild(el('div', k));
    const cell = el('div');
    if (asHtml) cell.innerHTML = v;          // only our own constant markup
    else cell.appendChild(el('code', v ?? ''));
    target.appendChild(cell);
  }
}
function hints(t) {
  const h = [];
  if (t.read_only) h.push('<span class="pill ok">read-only</span>');
  if (t.destructive) h.push('<span class="pill warn">destructive</span>');
  if (t.open_world) h.push('<span class="pill warn">open-world</span>');
  return h.join(' ') || '<span class="muted">—</span>';
}
async function refresh() {
  const r = await fetch('/ui/api/state', { cache: 'no-store' });
  const s = await r.json();
  kv($('server'), [
    ['Roots', (s.roots || []).join('  |  ')],
    ['Shell', s.shell],
    ['Uptime', s.uptime],
    ['Key', s.key_masked + '  (from .runtime/secret.key)'],
    ['Profiles', (s.profiles || []).join(', ') || 'none'],
  ]);
  const t = s.tunnel;
  if (!t) {
    kv($('tunnel'), [['Provider', 'disabled']]);
  } else {
    kv($('tunnel'), [
      ['Provider', t.provider],
      ['Status', t.enabled ? '<span class="ok">published</span>' : '<span class="muted">not published</span>', true],
      ['Public URL', t.public_url || '—'],
      ['Detail', (t.detail || '').slice(0, 300)],
    ]);
  }
  const wsBody = $('workspaces').querySelector('tbody');
  wsBody.replaceChildren();
  for (const w of (s.workspaces || [])) {
    const tr = el('tr');
    tr.append(el('td', w.name), el('td', w.path));
    const action = el('td');
    const rm = el('button', 'Remove');
    rm.onclick = () => changeWorkspace('remove', { name: w.name });
    action.appendChild(rm);
    tr.appendChild(action);
    wsBody.appendChild(tr);
  }
  if (s.settings) {
    $('opt-heredoc').checked = !!s.settings.heredoc_hint;
    $('opt-redact').checked = s.settings.redact_output !== false;
  }

  const toolBody = $('tools').querySelector('tbody');
  toolBody.replaceChildren();
  for (const t of (s.tools || [])) {
    const tr = el('tr');
    const nameCell = el('td');
    nameCell.appendChild(el('code', t.name));
    const hintCell = el('td');
    hintCell.innerHTML = hints(t);
    const cardCell = el('td');
    if (t.destructive) {
      const cb = document.createElement('input');
      cb.type = 'checkbox';
      cb.checked = !!t.card;
      cb.onchange = () => saveCards();
      cb.dataset.tool = t.name;
      cardCell.appendChild(cb);
    } else {
      cardCell.appendChild(el('span', '—', 'muted'));
    }
    tr.append(nameCell, hintCell, cardCell, el('td', t.description || '', 'muted'));
    toolBody.appendChild(tr);
  }
  renderJobs(s.jobs || []);
}
async function toggle(action) {
  $('msg').textContent = action === 'enable' ? 'enabling…' : 'disabling…';
  $('btn-enable').disabled = $('btn-disable').disabled = true;
  try {
    const r = await fetch('/ui/api/tunnel/' + action, { method: 'POST', headers: { 'X-Local-UI': '1' } });
    const j = await r.json();
    $('msg').textContent = j.ok ? 'done' : ('error: ' + (j.error || 'unknown'));
    if (j.state) renderState(j.state);
  } catch (e) {
    $('msg').textContent = 'error: ' + e;
  } finally {
    $('btn-enable').disabled = $('btn-disable').disabled = false;
    setTimeout(refresh, 600);
  }
}
function renderState(s) {
  const t = s.tunnel || { provider: 'disabled' };
  kv($('tunnel'), [
    ['Provider', t.provider],
    ['Status', t.enabled ? '<span class="ok">published</span>' : '<span class="muted">not published</span>', true],
    ['Public URL', t.public_url || '—'],
    ['Detail', (t.detail || '').slice(0, 300)],
  ]);
}
function renderJobs(jobs) {
  const jobBody = $('jobs').querySelector('tbody');
  jobBody.replaceChildren();
  for (const j of jobs) {
    const tr = el('tr');
    const idCell = el('td');
    idCell.appendChild(el('code', j.id));
    const cmdCell = el('td');
    cmdCell.appendChild(el('code', j.command || ''));
    const action = el('td');
    if (j.status === 'running') {
      const btn = el('button', 'Cancel');
      btn.onclick = () => cancelJob(j.id);
      action.appendChild(btn);
    } else {
      action.appendChild(el('span', '—', 'muted'));
    }
    tr.append(idCell, el('td', j.status), el('td', j.exit_code ?? '—'), el('td', j.started_at), cmdCell, action);
    jobBody.appendChild(tr);
  }
}
async function cancelJob(id) {
  $('jobs-msg').textContent = 'cancelling ' + id + '…';
  try {
    const r = await fetch('/ui/api/jobs/cancel', {
      method: 'POST', headers: { 'Content-Type': 'application/json', 'X-Local-UI': '1' },
      body: JSON.stringify({ id }),
    });
    const j = await r.json();
    $('jobs-msg').textContent = j.ok ? j.message : ('error: ' + (j.error || 'unknown'));
    if (j.jobs) renderJobs(j.jobs);
  } catch (e) { $('jobs-msg').textContent = 'error: ' + e; }
}
async function cancelAllJobs() {
  $('jobs-msg').textContent = 'stopping…';
  try {
    const r = await fetch('/ui/api/jobs/cancel-all', { method: 'POST', headers: { 'X-Local-UI': '1' } });
    const j = await r.json();
    $('jobs-msg').textContent = j.ok ? j.message : ('error: ' + (j.error || 'unknown'));
    if (j.jobs) renderJobs(j.jobs);
  } catch (e) { $('jobs-msg').textContent = 'error: ' + e; }
}
async function changeWorkspace(action, payload) {
  $('ws-msg').textContent = 'working…';
  try {
    const r = await fetch('/ui/api/workspaces/' + action, {
      method: 'POST', headers: { 'Content-Type': 'application/json', 'X-Local-UI': '1' },
      body: JSON.stringify(payload),
    });
    const j = await r.json();
    $('ws-msg').textContent = j.ok ? 'done' : ('error: ' + (j.error || 'unknown'));
    if (j.state) renderWorkspaces(j.state);
    else refresh();
  } catch (e) {
    $('ws-msg').textContent = 'error: ' + e;
  }
}
async function saveCards() {
  const names = [];
  document.querySelectorAll('#tools input[type=checkbox]').forEach((cb) => {
    if (cb.checked && cb.dataset.tool) names.push(cb.dataset.tool);
  });
  try {
    const r = await fetch('/ui/api/settings', {
      method: 'POST', headers: { 'Content-Type': 'application/json', 'X-Local-UI': '1' },
      body: JSON.stringify({ approval_cards: names }),
    });
    const j = await r.json();
    $('ws-msg').textContent = j.ok ? ('cards: ' + (names.join(', ') || 'none')) : ('error: ' + (j.error || 'unknown'));
  } catch (e) { $('ws-msg').textContent = 'error: ' + e; }
}
async function saveSetting(key, value) {
  try {
    const r = await fetch('/ui/api/settings', {
      method: 'POST', headers: { 'Content-Type': 'application/json', 'X-Local-UI': '1' },
      body: JSON.stringify({ [key]: value }),
    });
    const j = await r.json();
    if (!j.ok) $('ws-msg').textContent = 'error: ' + (j.error || 'unknown');
  } catch (e) { $('ws-msg').textContent = 'error: ' + e; }
}
function renderWorkspaces(s) {
  const wsBody = $('workspaces').querySelector('tbody');
  wsBody.replaceChildren();
  for (const w of (s.workspaces || [])) {
    const tr = el('tr');
    tr.append(el('td', w.name), el('td', w.path));
    const action = el('td');
    const rm = el('button', 'Remove');
    rm.onclick = () => changeWorkspace('remove', { name: w.name });
    action.appendChild(rm);
    tr.appendChild(action);
    wsBody.appendChild(tr);
  }
}
$('btn-cancel-all').onclick = cancelAllJobs;
$('btn-ws-add').onclick = () => changeWorkspace('add', {
  name: $('ws-name').value.trim(),
  path: $('ws-path').value.trim(),
});
$('opt-heredoc').onchange = (e) => saveSetting('heredoc_hint', e.target.checked);
$('opt-redact').onchange = (e) => saveSetting('redact_output', e.target.checked);
$('btn-enable').onclick = () => toggle('enable');
$('btn-disable').onclick = () => toggle('disable');
refresh();
setInterval(refresh, 5000);
</script>
</body>
</html>`))
