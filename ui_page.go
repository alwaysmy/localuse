package main

import "html/template"

// The console page. Kept in its own file because it is the largest literal in
// the project, and because the Go template is a raw string: it must contain no
// backticks, so the inline script uses string concatenation throughout.
const uiPageHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.name}} console</title>
<style>
  :root{
    --bg:#f3f4f6; --surface:#ffffff; --surface-2:#fafbfc; --well:#f7f8fa;
    --line:#e4e7ec; --line-strong:#cfd4dc;
    --fg:#16191d; --fg-muted:#5b6472; --fg-faint:#8a93a1;
    --accent:#0b6bcb; --accent-hover:#095bb0; --accent-fg:#ffffff; --accent-soft:#e8f1fb;
    --danger:#c0392b; --danger-soft:#fdefed;
    --ok:#15803d; --ok-soft:#e6f4ea; --ok-line:#b7e0c3;
    --warn:#a2590a; --warn-soft:#fdf3e3;
    --radius:12px; --radius-sm:8px;
    --shadow:0 1px 2px rgba(16,24,40,.05),0 1px 3px rgba(16,24,40,.06);
    --mono:ui-monospace,SFMono-Regular,Consolas,"Liberation Mono",monospace;
  }
  /* Dark tokens are applied twice: by the media query when the operator has no
     explicit choice, and by data-theme="dark" when they picked dark themselves.
     data-theme="light" opts out of the media query entirely. */
  @media (prefers-color-scheme: dark){
    :root:not([data-theme="light"]){
      --bg:#0f1117; --surface:#171a21; --surface-2:#1b1f27; --well:#12151b;
      --line:#262b35; --line-strong:#39404c;
      --fg:#e7eaf0; --fg-muted:#9aa4b2; --fg-faint:#6d7684;
      --accent:#3b82f6; --accent-hover:#5b96f7; --accent-fg:#0b1220; --accent-soft:#16243a;
      --danger:#f0705f; --danger-soft:#2c1a19;
      --ok:#4ade80; --ok-soft:#13261a; --ok-line:#245536;
      --warn:#e0a252; --warn-soft:#2a2115;
      --shadow:none;
    }
  }
  :root[data-theme="dark"]{
      --bg:#0f1117; --surface:#171a21; --surface-2:#1b1f27; --well:#12151b;
      --line:#262b35; --line-strong:#39404c;
      --fg:#e7eaf0; --fg-muted:#9aa4b2; --fg-faint:#6d7684;
      --accent:#3b82f6; --accent-hover:#5b96f7; --accent-fg:#0b1220; --accent-soft:#16243a;
      --danger:#f0705f; --danger-soft:#2c1a19;
      --ok:#4ade80; --ok-soft:#13261a; --ok-line:#245536;
      --warn:#e0a252; --warn-soft:#2a2115;
      --shadow:none;
  }
  *{box-sizing:border-box}
  html,body{background:var(--bg);color:var(--fg)}
  body{margin:0;padding:26px 20px 60px;font:14px/1.5 ui-sans-serif,system-ui,-apple-system,"Segoe UI",sans-serif;-webkit-font-smoothing:antialiased}
  .wrap{max-width:1180px;margin:0 auto;display:flex;flex-direction:column;gap:16px}
  h2{font-size:12px;font-weight:650;letter-spacing:.07em;text-transform:uppercase;color:var(--fg-muted);margin:0}
  code{font-family:var(--mono);font-size:12.5px}
  .muted{color:var(--fg-muted);font-size:12.5px}

  /* ---- hero ---- */
  .hero{display:grid;grid-template-columns:minmax(220px,1fr) auto auto;gap:16px 28px;align-items:center;
        background:var(--surface);border:1px solid var(--line);border-radius:var(--radius);
        box-shadow:var(--shadow);padding:18px 22px}
  .hero-id{display:flex;align-items:center;gap:12px;min-width:0}
  .dot{width:9px;height:9px;border-radius:50%;background:var(--ok);box-shadow:0 0 0 3px var(--ok-soft);flex:none}
  .dot.down{background:var(--danger);box-shadow:0 0 0 3px var(--danger-soft)}
  .hero-name{font-size:16px;font-weight:650;letter-spacing:-.01em;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
  .hero-name .ver{color:var(--fg-faint);font-weight:500;font-size:12.5px}
  .hero-sub{color:var(--fg-muted);font-size:12.5px;margin-top:1px}
  .metrics{display:flex;gap:26px}
  .metric{display:flex;flex-direction:column;gap:1px}
  .metric-k{font-size:10.5px;letter-spacing:.08em;text-transform:uppercase;color:var(--fg-faint)}
  .metric-v{font-family:var(--mono);font-size:13px}
  .hero-actions{display:flex;align-items:center;gap:10px;justify-self:end;flex-wrap:wrap}

  /* ---- cards ---- */
  .grid-2{display:grid;grid-template-columns:1fr 1fr;gap:16px}
  @media (max-width:900px){.grid-2{grid-template-columns:1fr}.hero{grid-template-columns:1fr;justify-items:start}.hero-actions{justify-self:start}.metrics{gap:20px}}
  .card{background:var(--surface);border:1px solid var(--line);border-radius:var(--radius);box-shadow:var(--shadow);overflow:hidden}
  .card-h{display:flex;align-items:center;justify-content:space-between;gap:12px;padding:13px 18px;border-bottom:1px solid var(--line);background:var(--surface-2)}
  .card-b{padding:16px 18px}

  /* ---- key/value rows ---- */
  .kv{display:grid;grid-template-columns:max-content 1fr;gap:7px 18px;margin:0}
  .kv dt{color:var(--fg-faint);font-size:12.5px;white-space:nowrap}
  .kv dd{margin:0;min-width:0;overflow-wrap:anywhere;font-size:13px}
  .kv dd code{background:var(--well);border:1px solid var(--line);border-radius:6px;padding:1px 6px}

  /* ---- tables ---- */
  table.tbl{width:100%;border-collapse:collapse}
  table.tbl th{text-align:left;font-size:10.5px;letter-spacing:.07em;text-transform:uppercase;color:var(--fg-faint);
               font-weight:600;padding:0 10px 7px;border-bottom:1px solid var(--line)}
  table.tbl td{padding:9px 10px;border-bottom:1px solid var(--line);vertical-align:middle;font-size:13px}
  table.tbl tr:last-child td{border-bottom:none}
  table.tbl tbody tr:hover td{background:var(--well)}
  .t-name{font-family:var(--mono);font-size:12.5px;font-weight:500;white-space:nowrap}
  .t-purpose{color:var(--fg-muted);font-size:12.5px;max-width:520px}
  .col-actions{text-align:right;width:1%;white-space:nowrap}

  /* ---- pills ---- */
  .pill{display:inline-block;padding:1.5px 8px;border-radius:999px;font-size:10.5px;font-weight:600;
        letter-spacing:.03em;border:1px solid transparent;white-space:nowrap;margin-right:6px}
  .pill:last-child{margin-right:0}
  .pill-ro{color:var(--ok);background:var(--ok-soft);border-color:var(--ok-line)}
  .pill-dest{color:var(--warn);background:var(--warn-soft);border-color:color-mix(in srgb,var(--warn) 30%,transparent)}
  .pill-open{color:var(--fg-muted);background:var(--well);border-color:var(--line-strong)}
  .badge{display:inline-flex;align-items:center;gap:6px;padding:2px 10px;border-radius:999px;font-size:11.5px;font-weight:600}
  .badge-on{color:var(--ok);background:var(--ok-soft);border:1px solid var(--ok-line)}
  .badge-off{color:var(--fg-muted);background:var(--well);border:1px solid var(--line-strong)}

  /* ---- buttons ---- */
  .btn{font:inherit;font-size:12.5px;font-weight:550;padding:7px 14px;border-radius:var(--radius-sm);
       border:1px solid var(--line-strong);background:var(--surface);color:var(--fg);cursor:pointer;
       transition:background .12s,border-color .12s,color .12s;white-space:nowrap}
  .btn:hover{background:var(--well)}
  .btn:focus-visible{outline:2px solid var(--accent);outline-offset:2px}
  .btn-sm{padding:4px 10px;font-size:12px}
  .btn-primary{background:var(--accent);border-color:var(--accent);color:var(--accent-fg)}
  .btn-primary:hover{background:var(--accent-hover);border-color:var(--accent-hover)}
  .btn-danger{background:var(--danger-soft);border-color:transparent;color:var(--danger)}
  .btn-danger:hover{background:var(--danger);color:#fff}
  .btn-icon{min-width:56px;text-align:center;font-variant-numeric:tabular-nums}
  .btn:disabled{opacity:.45;cursor:default}
  .btn:disabled:hover{background:var(--surface)}

  /* ---- switch ---- */
  .switch{display:inline-flex;align-items:center;gap:10px;cursor:pointer;user-select:none;min-width:0}
  .switch input{position:absolute;opacity:0;width:0;height:0}
  .switch .track{position:relative;flex:none;width:38px;height:21px;border-radius:999px;
                 background:var(--line-strong);transition:background .15s}
  .switch .track::after{content:"";position:absolute;top:2.5px;left:2.5px;width:16px;height:16px;border-radius:50%;
                        background:#fff;box-shadow:0 1px 2px rgba(0,0,0,.25);transition:transform .15s}
  .switch input:checked+.track{background:var(--accent)}
  .switch input:checked+.track::after{transform:translateX(17px)}
  .switch input:focus-visible+.track{outline:2px solid var(--accent);outline-offset:2px}
  .switch input:disabled+.track{opacity:.5}
  .switch-text{display:flex;flex-direction:column;line-height:1.35}
  .switch-title{font-size:13px;font-weight:550}
  .switch-desc{font-size:12px;color:var(--fg-muted)}

  /* ---- forms ---- */
  input[type=text],textarea{font:inherit;font-size:13px;padding:7px 11px;border-radius:var(--radius-sm);
                   border:1px solid var(--line-strong);background:var(--surface);color:var(--fg);min-width:0}
  input[type=text]:focus,textarea:focus{outline:none;border-color:var(--accent);box-shadow:0 0 0 3px var(--accent-soft)}
  input[type=text]::placeholder,textarea::placeholder{color:var(--fg-faint)}
  textarea{width:100%;resize:vertical;line-height:1.45;font-family:var(--mono);font-size:12.5px}
  .row{display:flex;gap:10px;flex-wrap:wrap;align-items:center}
  .add-row{margin-top:14px}
  .add-row input#ws-path{flex:1;min-width:260px}

  /* ---- read-only fold ---- */
  details.ro{margin-top:16px;border-top:1px solid var(--line);padding-top:12px}
  details.ro>summary{cursor:pointer;font-size:12.5px;color:var(--fg-muted);list-style:none;
                     display:flex;align-items:center;gap:8px;padding:2px 0}
  details.ro>summary::-webkit-details-marker{display:none}
  details.ro>summary::before{content:"";width:6px;height:6px;border-right:1.6px solid currentColor;
                             border-bottom:1.6px solid currentColor;transform:rotate(-45deg);transition:transform .15s}
  details.ro[open]>summary::before{transform:rotate(45deg)}
  details.ro>summary:hover{color:var(--fg)}
  details.ro table{margin-top:10px}
  .toast{font-size:12.5px;min-height:18px}
  .toast.ok{color:var(--ok)}
  .toast.err{color:var(--danger)}
</style>
</head>
<body>
<div class="wrap">

  <header class="hero">
    <div class="hero-id">
      <span class="dot" id="dot" title="server state"></span>
      <div style="min-width:0">
        <div class="hero-name">{{.name}} <span class="ver">v{{.version}}</span></div>
        <div class="hero-sub" id="hero-sub">loading…</div>
      </div>
    </div>
    <div class="metrics">
      <div class="metric"><span class="metric-k">Uptime</span><span class="metric-v" id="m-uptime">—</span></div>
      <div class="metric"><span class="metric-k">Tools</span><span class="metric-v" id="m-tools">—</span></div>
      <div class="metric"><span class="metric-k">Shell</span><span class="metric-v" id="m-shell">—</span></div>
    </div>
    <div class="hero-actions">
      <label class="switch" title="Publish this server on the internet">
        <input type="checkbox" id="funnel-toggle">
        <span class="track"></span>
        <span class="switch-title" id="funnel-label">Public access</span>
      </label>
      <button class="btn" id="btn-copy">Copy MCP URL</button>
      <button class="btn btn-danger" id="btn-rotate" title="Invalidate the current URL for every client">Reset key</button>
      <button class="btn btn-icon" id="btn-theme" title="Theme: auto" aria-label="Theme">Auto</button>
    </div>
  </header>

  <div class="grid-2">
    <section class="card">
      <div class="card-h"><h2>Server</h2><span class="muted" id="server-note"></span></div>
      <div class="card-b"><dl class="kv" id="kv-server"></dl></div>
    </section>
    <section class="card">
      <div class="card-h"><h2>Public access</h2><span class="badge badge-off" id="tunnel-badge">unknown</span></div>
      <div class="card-b"><dl class="kv" id="kv-tunnel"></dl></div>
    </section>
  </div>

  <section class="card">
    <div class="card-h"><h2>Workspaces</h2><span class="toast" id="ws-msg"></span></div>
    <div class="card-b">
      <table class="tbl" id="workspaces">
        <thead><tr><th>Name</th><th>Path</th><th class="col-actions"></th></tr></thead>
        <tbody></tbody>
      </table>
      <div class="row add-row">
        <input type="text" id="ws-name" placeholder="name (optional)" size="18">
        <input type="text" id="ws-path" placeholder="D:\\path\\to\\project">
        <button class="btn btn-primary" id="btn-ws-add">Add workspace</button>
      </div>
    </div>
  </section>

  <section class="card">
    <div class="card-h"><h2>Behaviour</h2><span class="muted">applies to the next request, no restart</span></div>
    <div class="card-b" style="display:flex;flex-direction:column;gap:14px">
      <label class="switch">
        <input type="checkbox" id="opt-redact">
        <span class="track"></span>
        <span class="switch-text">
          <span class="switch-title">Redact credentials in tool output</span>
          <span class="switch-desc">Mask API keys, tokens and private-key blocks before results leave this machine.</span>
        </span>
      </label>
    </div>
  </section>

  <section class="card">
    <div class="card-h"><h2>Instructions &amp; Prompts</h2><span class="toast" id="prompt-msg"></span></div>
    <div class="card-b" style="display:flex;flex-direction:column;gap:14px">
      <div id="prompt-presets" style="display:flex;flex-direction:column;gap:12px"></div>
      <div style="border-top:1px solid var(--line);padding-top:14px;display:flex;flex-direction:column;gap:8px">
        <label for="opt-custom-prompt" class="switch-title">Custom instructions</label>
        <span class="switch-desc">Appended to MCP initialize instructions (applies on the next session / initialize).</span>
        <textarea id="opt-custom-prompt" rows="4" placeholder="e.g. Always run go test after edits; prefer omp for subagents..."></textarea>
        <div class="row">
          <button class="btn btn-primary btn-sm" id="btn-save-prompt">Save custom prompt</button>
          <button class="btn btn-sm" id="btn-clear-prompt">Clear</button>
        </div>
      </div>
    </div>
  </section>

  <section class="card">
    <div class="card-h"><h2>Tools</h2><span class="muted" id="tools-summary"></span></div>
    <div class="card-b">
      <table class="tbl" id="tools-writable">
        <thead><tr><th>Name</th><th>Hints</th><th>Allow card</th><th>Purpose</th></tr></thead>
        <tbody></tbody>
      </table>
      <details class="ro">
        <summary>Read-only tools — never ask for confirmation</summary>
        <table class="tbl" id="tools-readonly">
          <thead><tr><th>Name</th><th>Hints</th><th>Purpose</th></tr></thead>
          <tbody></tbody>
        </table>
      </details>
    </div>
  </section>

  <section class="card">
    <div class="card-h"><h2>Jobs</h2><span class="toast" id="jobs-msg"></span></div>
    <div class="card-b">
      <div class="row" style="margin-bottom:12px">
        <button class="btn btn-danger btn-sm" id="btn-cancel-all">Stop all running jobs</button>
      </div>
      <table class="tbl" id="jobs">
        <thead><tr><th>Id</th><th>Status</th><th>Exit</th><th>Started</th><th>Command</th><th class="col-actions"></th></tr></thead>
        <tbody></tbody>
      </table>
    </div>
  </section>

</div>

<script>
// Pick the saved theme before the first paint; otherwise a dark-mode machine
// flashes dark, then repaints light once the toggle's state loads.
(function () {
  try {
    var t = localStorage.getItem('ui-theme');
    if (t === 'light' || t === 'dark') { document.documentElement.dataset.theme = t; }
  } catch (e) {}
})();
var $ = function (id) { return document.getElementById(id); };
var UI_HEADERS = { 'Content-Type': 'application/json', 'X-Local-UI': '1' };
var lastState = null;

var THEMES = ['auto', 'light', 'dark'];
function currentTheme() {
  try {
    var t = localStorage.getItem('ui-theme');
    return (t === 'light' || t === 'dark') ? t : 'auto';
  } catch (e) { return 'auto'; }
}
function applyTheme(t) {
  if (t === 'auto') {
    delete document.documentElement.dataset.theme;
    try { localStorage.removeItem('ui-theme'); } catch (e) {}
  } else {
    document.documentElement.dataset.theme = t;
    try { localStorage.setItem('ui-theme', t); } catch (e) {}
  }
  var btn = $('btn-theme');
  btn.textContent = t === 'auto' ? 'Auto' : (t === 'light' ? 'Light' : 'Dark');
  btn.title = 'Theme: ' + t + ' (click to change)';
}
function cycleTheme() {
  var i = THEMES.indexOf(currentTheme());
  applyTheme(THEMES[(i + 1) % THEMES.length]);
}
function el(tag, text, cls) {
  var n = document.createElement(tag);
  if (text !== undefined && text !== null) { n.textContent = String(text); }
  if (cls) { n.className = cls; }
  return n;
}
function toast(id, msg, ok) {
  var n = $(id);
  n.textContent = msg || '';
  n.className = 'toast ' + (msg ? (ok ? 'ok' : 'err') : '');
}
function kv(rows) {
  var host = $('kv-server');
  return host;
}
function fillKv(host, rows) {
  host.replaceChildren();
  rows.forEach(function (pair) {
    host.appendChild(el('dt', pair[0]));
    var dd = el('dd');
    if (pair[2]) { dd.innerHTML = pair[1]; } else { dd.appendChild(el('code', pair[1] === undefined ? '—' : pair[1])); }
    host.appendChild(dd);
  });
}
function pillHints(t) {
  var frag = document.createDocumentFragment();
  if (t.read_only) { frag.appendChild(el('span', 'read-only', 'pill pill-ro')); }
  if (t.destructive) { frag.appendChild(el('span', 'destructive', 'pill pill-dest')); }
  if (t.open_world) { frag.appendChild(el('span', 'open-world', 'pill pill-open')); }
  return frag;
}

function render(s) {
  lastState = s;
  $('m-uptime').textContent = s.uptime || '—';
  $('m-tools').textContent = String((s.tools || []).length);
  $('m-shell').textContent = s.shell || '—';

  var tunnel = s.tunnel;
  var published = !!(tunnel && tunnel.enabled);
  $('dot').className = 'dot';
  $('hero-sub').textContent = published
    ? 'Running · published to the internet'
    : 'Running · reachable from this machine only';

  var toggle = $('funnel-toggle');
  toggle.checked = published;
  $('funnel-label').textContent = published ? 'Public: on' : 'Public: off';
  $('tunnel-badge').textContent = published ? 'published' : 'not published';
  $('tunnel-badge').className = 'badge ' + (published ? 'badge-on' : 'badge-off');

  fillKv($('kv-server'), [
    ['Name', s.name],
    ['Roots', (s.roots || []).join('   ')],
    ['Shell', s.shell],
    ['Key', s.key_masked + '  ·  .runtime/secret.key'],
    ['Profiles', (s.profiles || []).join(', ') || 'none']
  ]);
  fillKv($('kv-tunnel'), [
    ['Provider', tunnel ? tunnel.provider : 'disabled'],
    ['Public URL', (tunnel && tunnel.public_url) || '—'],
    ['Detail', ((tunnel && tunnel.detail) || '—').slice(0, 160)]
  ]);

  renderWorkspaces(s.workspaces || []);

  if (s.settings) {
    $('opt-redact').checked = s.settings.redact_output !== false;
  }
  renderPromptPresets(s.prompt_presets || []);
  var cpEl = $('opt-custom-prompt');
  if (cpEl && !window._customPromptDirty && document.activeElement !== cpEl) {
    cpEl.value = s.custom_prompt || '';
  }

  var list = s.tools || [];
  var writable = list.filter(function (t) { return t.destructive; });
  var readonly = list.filter(function (t) { return !t.destructive; });
  $('tools-summary').textContent = writable.length + ' configurable · ' + readonly.length + ' read-only';

  var wb = $('tools-writable').querySelector('tbody');
  wb.replaceChildren();
  writable.forEach(function (t) {
    var tr = el('tr');
    tr.appendChild(el('td', t.name, 't-name'));
    var hints = el('td'); hints.appendChild(pillHints(t)); tr.appendChild(hints);
    var cardCell = el('td');
    var lab = el('label', null, 'switch');
    var cb = document.createElement('input');
    cb.type = 'checkbox';
    cb.checked = !!t.card;
    cb.onchange = saveCards;
    cb.dataset.tool = t.name;
    lab.appendChild(cb);
    lab.appendChild(el('span', null, 'track'));
    cardCell.appendChild(lab);
    tr.appendChild(cardCell);
    tr.appendChild(el('td', t.description || '', 't-purpose'));
    wb.appendChild(tr);
  });

  var rb = $('tools-readonly').querySelector('tbody');
  rb.replaceChildren();
  readonly.forEach(function (t) {
    var tr = el('tr');
    tr.appendChild(el('td', t.name, 't-name'));
    var hints = el('td'); hints.appendChild(pillHints(t)); tr.appendChild(hints);
    tr.appendChild(el('td', t.description || '', 't-purpose'));
    rb.appendChild(tr);
  });

  renderJobs(s.jobs || []);
}

function renderWorkspaces(rows) {
  var body = $('workspaces').querySelector('tbody');
  body.replaceChildren();
  rows.forEach(function (w) {
    var tr = el('tr');
    tr.appendChild(el('td', w.name));
    tr.appendChild(el('td', w.path));
    var act = el('td', null, 'col-actions');
    var btn = el('button', 'Remove', 'btn btn-sm btn-danger');
    btn.onclick = function () { wsAction('remove', { name: w.name }); };
    act.appendChild(btn);
    tr.appendChild(act);
    body.appendChild(tr);
  });
}

function renderJobs(rows) {
  var body = $('jobs').querySelector('tbody');
  body.replaceChildren();
  if (!rows.length) {
    var tr = el('tr');
    var td = el('td', 'No jobs yet.', 'muted');
    td.colSpan = 6;
    tr.appendChild(td);
    body.appendChild(tr);
    return;
  }
  rows.forEach(function (j) {
    var tr = el('tr');
    tr.appendChild(el('td', j.id, 't-name'));
    var st = el('td');
    st.appendChild(el('span', j.status, 'pill ' + (j.status === 'running' ? 'pill-open' : (j.status === 'succeeded' ? 'pill-ro' : 'pill-dest'))));
    tr.appendChild(st);
    tr.appendChild(el('td', j.exit_code === undefined || j.exit_code === null ? '—' : String(j.exit_code)));
    tr.appendChild(el('td', j.started_at, 'muted'));
    tr.appendChild(el('td', j.command || '', 't-purpose'));
    var act = el('td', null, 'col-actions');
    if (j.status === 'running') {
      var btn = el('button', 'Cancel', 'btn btn-sm btn-danger');
      btn.onclick = function () { cancelJob(j.id); };
      act.appendChild(btn);
    }
    tr.appendChild(act);
    body.appendChild(tr);
  });
}

async function refresh() {
  try {
    var r = await fetch('/ui/api/state', { cache: 'no-store' });
    render(await r.json());
  } catch (e) {
    $('dot').className = 'dot down';
    $('hero-sub').textContent = 'Cannot reach the server';
  }
}

async function post(url, body) {
  var r = await fetch(url, {
    method: 'POST',
    headers: UI_HEADERS,
    body: body === undefined ? undefined : JSON.stringify(body)
  });
  return r.json();
}

async function saveCards() {
  var names = [];
  document.querySelectorAll('#tools-writable input[type=checkbox]').forEach(function (cb) {
    if (cb.checked && cb.dataset.tool) { names.push(cb.dataset.tool); }
  });
  var j = await post('/ui/api/settings', { approval_cards: names });
  toast('ws-msg', j.ok ? ('Allow cards: ' + (names.join(', ') || 'none')) : ('error: ' + (j.error || 'unknown')), j.ok);
  if (j.state) { render(j.state); }
}

async function saveToggle(key, value, msgId) {
  var j = await post('/ui/api/settings', (function () { var o = {}; o[key] = value; return o; })());
  toast(msgId || 'ws-msg', j.ok ? 'saved' : ('error: ' + (j.error || 'unknown')), j.ok);
  if (j.state) { render(j.state); }
}

async function wsAction(action, payload) {
  var j = await post('/ui/api/workspaces/' + action, payload);
  toast('ws-msg', j.ok ? (action === 'add' ? ('added ' + j.added.name) : 'removed') : ('error: ' + (j.error || 'unknown')), j.ok);
  if (j.ok) { $('ws-name').value = ''; $('ws-path').value = ''; }
  await refresh();
}

async function cancelJob(id) {
  var j = await post('/ui/api/jobs/cancel', { id: id });
  toast('jobs-msg', j.ok ? j.message : ('error: ' + (j.error || 'unknown')), j.ok);
  if (j.jobs) { renderJobs(j.jobs); }
}

async function cancelAll() {
  var j = await post('/ui/api/jobs/cancel-all');
  toast('jobs-msg', j.ok ? j.message : ('error: ' + (j.error || 'unknown')), j.ok);
  if (j.jobs) { renderJobs(j.jobs); }
}

async function toggleFunnel(on) {
  var j = await post('/ui/api/tunnel/' + (on ? 'enable' : 'disable'));
  if (j.ok) {
    toast('ws-msg', on ? 'public access enabled' : 'public access disabled', true);
    await refresh();
  } else {
    $('funnel-toggle').checked = !on;
    toast('ws-msg', 'error: ' + (j.error || 'unknown'), false);
  }
}

async function rotateKey() {
  var ok = window.confirm('Every client using the current URL stops working immediately, ' +
    'including any Gemini custom app already registered with it.\r\n\r\nIssue a new key?');
  if (!ok) { return; }
  var j = await post('/ui/api/key/rotate');
  if (j.ok) {
    toast('ws-msg', 'new key issued — copy the URL again', true);
    await refresh();
  } else {
    toast('ws-msg', 'error: ' + (j.error || 'unknown'), false);
  }
}

async function copyEndpoint() {
  var btn = $('btn-copy');
  try {
    var r = await fetch('/ui/api/endpoint', { cache: 'no-store' });
    var j = await r.json();
    var url = j.public || j.local;
    await navigator.clipboard.writeText(url);
    btn.textContent = 'Copied';
    setTimeout(function () { btn.textContent = 'Copy MCP URL'; }, 1600);
  } catch (e) {
    btn.textContent = 'Copy failed';
    setTimeout(function () { btn.textContent = 'Copy MCP URL'; }, 1600);
  }
}

function renderPromptPresets(list) {
  var box = $('prompt-presets');
  if (!box) { return; }
  box.replaceChildren();
  list.forEach(function (p) {
    var lab = el('label', null, 'switch');
    var cb = document.createElement('input');
    cb.type = 'checkbox';
    cb.checked = !!p.enabled;
    cb.onchange = function () { savePromptPreset(p.id, cb.checked); };
    lab.appendChild(cb);
    lab.appendChild(el('span', null, 'track'));
    var txt = el('span', null, 'switch-text');
    txt.appendChild(el('span', p.title, 'switch-title'));
    txt.appendChild(el('span', p.description, 'switch-desc'));
    lab.appendChild(txt);
    box.appendChild(lab);
  });
}

async function savePromptPreset(id, on) {
  var payload = {};
  payload[id] = !!on;
  var j = await post('/ui/api/settings', { prompt_presets: payload });
  toast('prompt-msg', j.ok ? 'saved' : ('error: ' + (j.error || 'unknown')), j.ok);
  if (j.state) { render(j.state); }
}

async function saveCustomPrompt(text) {
  var j = await post('/ui/api/settings', { custom_prompt: text });
  if (j.ok) { window._customPromptDirty = false; }
  toast('prompt-msg', j.ok ? 'custom prompt saved' : ('error: ' + (j.error || 'unknown')), j.ok);
  if (j.state) { render(j.state); }
}

$('funnel-toggle').onchange = function (e) { toggleFunnel(e.target.checked); };
$('opt-redact').onchange = function (e) { saveToggle('redact_output', e.target.checked); };
$('opt-custom-prompt').oninput = function () { window._customPromptDirty = true; };
$('btn-save-prompt').onclick = function () { saveCustomPrompt($('opt-custom-prompt').value); };
$('btn-clear-prompt').onclick = function () {
  $('opt-custom-prompt').value = '';
  saveCustomPrompt('');
};
$('btn-ws-add').onclick = function () {
  wsAction('add', { name: $('ws-name').value.trim(), path: $('ws-path').value.trim() });
};
$('btn-cancel-all').onclick = cancelAll;
$('btn-theme').onclick = cycleTheme;
$('btn-copy').onclick = copyEndpoint;
$('btn-rotate').onclick = rotateKey;

applyTheme(currentTheme());
refresh();
setInterval(refresh, 5000);
</script>
</body>
</html>`

var uiTemplate = template.Must(template.New("ui").Parse(uiPageHTML))
