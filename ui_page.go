package main

import "html/template"

// The console page. Kept in its own file because it is the largest literal in
// the project, and because the Go template is a raw string: it must contain no
// backticks, so the inline script uses string concatenation throughout.
const uiPageHTML = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.name}} Console</title>
<link rel="icon" type="image/png" href="/icon.png">
<style>
  :root{
    --bg:#f3f4f6; --sidebar:#f8f9fb; --surface:#ffffff; --surface-2:#fafbfc; --well:#f3f4f6;
    --line:#e5e7eb; --line-strong:#d1d5db;
    --fg:#111827; --fg-muted:#6b7280; --fg-faint:#9ca3af;
    --accent:#111827; --accent-hover:#374151; --accent-fg:#ffffff; --accent-soft:#f3f4f6;
    --blue:#2563eb; --blue-soft:#eff6ff;
    --switch-on:#111827; --switch-knob:#ffffff;
    --omp-bg:#eef2ff; --omp-fg:#4338ca; --omp-bd:#c7d2fe;
    --codex-bg:#ecfdf5; --codex-fg:#047857; --codex-bd:#a7f3d0;
    --pi-bg:#fef3c7; --pi-fg:#b45309; --pi-bd:#fde68a;
    --oc-bg:#f3e8ff; --oc-fg:#7e22ce; --oc-bd:#e9d5ff;
    --danger:#dc2626; --danger-soft:#fef2f2;
    --ok:#16a34a; --ok-soft:#f0fdf4; --ok-line:#bbf7d0;
    --warn:#d97706; --warn-soft:#fffbeb;
    --radius:12px; --radius-sm:8px;
    --shadow:0 1px 2px rgba(16,24,40,.04);
    --shadow-lg:0 10px 30px rgba(16,24,40,.14),0 2px 8px rgba(16,24,40,.08);
    --mono:ui-monospace,SFMono-Regular,Consolas,"Liberation Mono",monospace;
  }
  @media (prefers-color-scheme: dark){
    :root:not([data-theme="light"]){
      --bg:#0f1117; --sidebar:#13161e; --surface:#171a21; --surface-2:#1c2029; --well:#12151c;
      --line:#262b36; --line-strong:#383f4d;
      --fg:#e7eaf0; --fg-muted:#9aa4b2; --fg-faint:#6d7684;
      --accent:#e7eaf0; --accent-hover:#ffffff; --accent-fg:#0f1117; --accent-soft:#232834;
      --blue:#3b82f6; --blue-soft:#172554;
      --switch-on:#3b82f6; --switch-knob:#ffffff;
      --omp-bg:#1e1b4b; --omp-fg:#a5b4fc; --omp-bd:#312e81;
      --codex-bg:#064e3b; --codex-fg:#6ee7b7; --codex-bd:#065f46;
      --pi-bg:#451a03; --pi-fg:#fcd34d; --pi-bd:#78350f;
      --oc-bg:#3b0764; --oc-fg:#d8b4fe; --oc-bd:#581c87;
      --danger:#f87171; --danger-soft:#2c1618;
      --ok:#4ade80; --ok-soft:#12291a; --ok-line:#1f4d2e;
      --warn:#fbbf24; --warn-soft:#2b2112;
      --shadow:none;
      --shadow-lg:0 14px 36px rgba(0,0,0,.55);
    }
  }
  :root[data-theme="dark"]{
      --bg:#0f1117; --sidebar:#13161e; --surface:#171a21; --surface-2:#1c2029; --well:#12151c;
      --line:#262b36; --line-strong:#383f4d;
      --fg:#e7eaf0; --fg-muted:#9aa4b2; --fg-faint:#6d7684;
      --accent:#e7eaf0; --accent-hover:#ffffff; --accent-fg:#0f1117; --accent-soft:#232834;
      --blue:#3b82f6; --blue-soft:#172554;
      --switch-on:#3b82f6; --switch-knob:#ffffff;
      --omp-bg:#1e1b4b; --omp-fg:#a5b4fc; --omp-bd:#312e81;
      --codex-bg:#064e3b; --codex-fg:#6ee7b7; --codex-bd:#065f46;
      --pi-bg:#451a03; --pi-fg:#fcd34d; --pi-bd:#78350f;
      --oc-bg:#3b0764; --oc-fg:#d8b4fe; --oc-bd:#581c87;
      --danger:#f87171; --danger-soft:#2c1618;
      --ok:#4ade80; --ok-soft:#12291a; --ok-line:#1f4d2e;
      --warn:#fbbf24; --warn-soft:#2b2112;
      --shadow:none;
      --shadow-lg:0 14px 36px rgba(0,0,0,.55);
  }

  *{box-sizing:border-box}
  html,body{height:100%;margin:0;background:var(--bg);color:var(--fg)}
  body{font:14px/1.5 ui-sans-serif,system-ui,-apple-system,"Segoe UI","Microsoft YaHei",sans-serif;-webkit-font-smoothing:antialiased}
  code{font-family:var(--mono);font-size:12.5px}
  .muted{color:var(--fg-muted);font-size:12.5px}

  /* ---- App Shell (Magpie-inspired sidebar) ---- */
  .shell{display:grid;grid-template-columns:228px 1fr;min-height:100vh}
  .sidebar{background:var(--sidebar);border-right:1px solid var(--line);display:flex;flex-direction:column;padding:16px 12px;gap:18px;position:sticky;top:0;height:100vh;overflow-y:auto}
  .brand{display:flex;align-items:center;gap:10px;padding:4px 8px}
  .brand img{width:24px;height:24px;border-radius:6px;flex:none}
  .brand-title{font-size:15px;font-weight:700;letter-spacing:-.01em}
  .brand-ver{font-size:11.5px;color:var(--fg-faint);margin-left:auto;font-family:var(--mono)}

  .nav-group{display:flex;flex-direction:column;gap:2px}
  .nav-label{font-size:11px;font-weight:600;color:var(--fg-faint);padding:4px 10px 6px;letter-spacing:.04em}
  .nav-item{display:flex;align-items:center;gap:9px;padding:8px 10px;border-radius:8px;border:none;background:transparent;
            color:var(--fg-muted);font:inherit;font-size:13.5px;font-weight:500;cursor:pointer;text-align:left;width:100%;transition:background .12s,color .12s}
  .nav-item:hover{background:var(--well);color:var(--fg)}
  .nav-item.active{background:var(--surface);color:var(--fg);font-weight:600;box-shadow:var(--shadow);border:1px solid var(--line)}
  .nav-item .nav-count{margin-left:auto;font-size:11px;color:var(--fg-faint);font-family:var(--mono)}
  .nav-ico{width:16px;text-align:center;font-size:13px;opacity:.85;flex:none}

  .sidebar-foot{margin-top:auto;padding-top:12px;border-top:1px solid var(--line);display:flex;flex-direction:column;gap:8px}
  .status-pill{display:flex;align-items:center;gap:8px;padding:7px 10px;border-radius:8px;background:var(--surface);border:1px solid var(--line);font-size:12px;color:var(--fg-muted)}
  .dot{width:8px;height:8px;border-radius:50%;background:var(--ok);box-shadow:0 0 0 3px var(--ok-soft);flex:none}
  .dot.off{background:var(--fg-faint);box-shadow:none}
  .dot.down{background:var(--danger);box-shadow:0 0 0 3px var(--danger-soft)}

  /* ---- Main area ---- */
  .main{display:flex;flex-direction:column;min-width:0}
  .topbar{display:flex;align-items:center;justify-content:space-between;gap:12px;padding:14px 28px;border-bottom:1px solid var(--line);background:var(--surface);position:sticky;top:0;z-index:10}
  .crumb{font-size:13.5px;color:var(--fg-muted);display:flex;align-items:center;gap:6px}
  .crumb strong{color:var(--fg);font-weight:650}
  .topbar-actions{display:flex;align-items:center;gap:8px;flex-wrap:wrap}

  .content{max-width:980px;width:100%;margin:0 auto;padding:24px 28px 64px;display:flex;flex-direction:column;gap:18px}
  .view{display:none;flex-direction:column;gap:16px}
  .view.active{display:flex}

  .page-intro{font-size:13px;color:var(--fg-muted);margin:0;line-height:1.55}
  .toolbar{display:flex;align-items:center;justify-content:space-between;gap:12px;flex-wrap:wrap}

  /* ---- Cards & rows ---- */
  .card{background:var(--surface);border:1px solid var(--line);border-radius:var(--radius);box-shadow:var(--shadow);overflow:hidden}
  .card-h{display:flex;align-items:center;justify-content:space-between;gap:12px;padding:13px 18px;border-bottom:1px solid var(--line);background:var(--surface-2)}
  .card-h h2{margin:0;font-size:13px;font-weight:650;color:var(--fg)}
  .card-b{padding:16px 18px}

  /* ---- Magpie-style Agent list ---- */
  .agent-list{background:var(--surface);border:1px solid var(--line);border-radius:var(--radius);box-shadow:var(--shadow);overflow:visible}
  .agent-row{display:grid;grid-template-columns:minmax(220px,1fr) auto auto auto;align-items:center;gap:12px 16px;
             padding:14px 18px;border-bottom:1px solid var(--line);transition:background .1s}
  .agent-row:last-child{border-bottom:none}
  .agent-row:hover{background:var(--surface-2)}
  .agent-row.disabled{opacity:.55}
  .agent-info{display:flex;align-items:center;gap:12px;min-width:0}
  .agent-badge{width:34px;height:34px;border-radius:9px;display:flex;align-items:center;justify-content:center;
               font-family:var(--mono);font-size:11.5px;font-weight:700;flex:none;border:1px solid var(--line)}
  .bg-omp{background:var(--omp-bg);color:var(--omp-fg);border-color:var(--omp-bd)}
  .bg-codex{background:var(--codex-bg);color:var(--codex-fg);border-color:var(--codex-bd)}
  .bg-pi{background:var(--pi-bg);color:var(--pi-fg);border-color:var(--pi-bd)}
  .bg-opencode{background:var(--oc-bg);color:var(--oc-fg);border-color:var(--oc-bd)}
  .bg-default{background:var(--well);color:var(--fg-muted)}

  .agent-meta{min-width:0;display:flex;flex-direction:column;gap:2px}
  .agent-title-line{display:flex;align-items:center;gap:8px;flex-wrap:wrap}
  .agent-name{font-size:14px;font-weight:650;color:var(--fg)}
  .agent-backend{font-size:11.5px;color:var(--fg-faint);font-family:var(--mono)}
  .agent-sub{display:flex;align-items:center;gap:6px;font-size:12px;color:var(--fg-muted);white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
  .agent-sub .mini-dot{width:6px;height:6px;border-radius:50%;background:var(--ok);flex:none}
  .agent-sub .mini-dot.missing{background:var(--danger)}

  /* ---- Model picker button (Magpie style) ---- */
  .model-btn{display:inline-flex;align-items:center;justify-content:space-between;gap:8px;min-width:220px;max-width:270px;
             padding:6px 11px;border-radius:8px;border:1px solid var(--line-strong);background:var(--surface);color:var(--fg);
             font:inherit;font-size:12.5px;cursor:pointer;transition:border-color .12s,background .12s;text-align:left}
  .model-btn:hover{background:var(--well);border-color:var(--fg-muted)}
  .model-btn-text{white-space:nowrap;overflow:hidden;text-overflow:ellipsis;font-family:var(--mono);font-size:12px}
  .model-btn-caret{color:var(--fg-faint);font-size:10px;flex:none}

  /* ---- Popover for searchable model list ---- */
  .popover{position:fixed;z-index:100;width:380px;max-width:calc(100vw - 24px);background:var(--surface);
           border:1px solid var(--line-strong);border-radius:12px;box-shadow:var(--shadow-lg);display:none;flex-direction:column;overflow:hidden}
  .popover.open{display:flex}
  .popover-head{padding:10px;border-bottom:1px solid var(--line);display:flex;gap:8px;align-items:center}
  .popover-head input{flex:1;font-size:12.5px;padding:6px 10px}
  .popover-list{max-height:320px;overflow-y:auto;padding:6px}
  .popover-group{font-size:10.5px;font-weight:650;text-transform:uppercase;letter-spacing:.06em;color:var(--fg-faint);padding:8px 8px 4px}
  .popover-item{display:flex;flex-direction:column;gap:2px;width:100%;text-align:left;padding:7px 9px;border-radius:7px;border:none;
                background:transparent;color:var(--fg);cursor:pointer;font:inherit}
  .popover-item:hover{background:var(--well)}
  .popover-item.selected{background:var(--blue-soft);color:var(--blue)}
  .popover-item-top{display:flex;align-items:center;justify-content:space-between;gap:8px}
  .popover-item-name{font-size:12.5px;font-weight:600;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
  .popover-item-ctx{font-size:11px;color:var(--fg-faint);font-family:var(--mono);flex:none}
  .popover-item-id{font-size:11.5px;color:var(--fg-muted);font-family:var(--mono);overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
  .popover-foot{padding:8px 10px;border-top:1px solid var(--line);background:var(--surface-2);display:flex;gap:6px;align-items:center}
  .popover-foot input{flex:1;font-size:12px;padding:5px 8px;font-family:var(--mono)}

  /* ---- KPI grid & KV ---- */
  .kpi-grid{display:grid;grid-template-columns:repeat(4,1fr);gap:12px}
  .kpi{background:var(--surface);border:1px solid var(--line);border-radius:var(--radius);padding:14px 16px;display:flex;flex-direction:column;gap:4px}
  .kpi-k{font-size:11.5px;color:var(--fg-muted)}
  .kpi-v{font-size:18px;font-weight:700;font-family:var(--mono);letter-spacing:-.02em}
  .kv{display:grid;grid-template-columns:120px 1fr;gap:10px 16px;margin:0;align-items:center}
  .kv dt{color:var(--fg-muted);font-size:13px}
  .kv dd{margin:0;min-width:0;overflow-wrap:anywhere;font-size:13px;display:flex;align-items:center;gap:8px;flex-wrap:wrap}
  .kv dd code{background:var(--well);border:1px solid var(--line);border-radius:6px;padding:2px 8px}

  /* ---- Tables ---- */
  table.tbl{width:100%;border-collapse:collapse}
  table.tbl th{text-align:left;font-size:11px;letter-spacing:.05em;text-transform:uppercase;color:var(--fg-faint);
               font-weight:600;padding:0 10px 8px;border-bottom:1px solid var(--line)}
  table.tbl td{padding:10px;border-bottom:1px solid var(--line);vertical-align:middle;font-size:13px}
  table.tbl tr:last-child td{border-bottom:none}
  table.tbl tbody tr:hover td{background:var(--surface-2)}
  .t-name{font-family:var(--mono);font-size:12.5px;font-weight:600;white-space:nowrap}
  .t-purpose{color:var(--fg-muted);font-size:12.5px}
  .col-actions{text-align:right;width:1%;white-space:nowrap}

  /* ---- Pills & Badges ---- */
  .pill{display:inline-block;padding:1.5px 8px;border-radius:999px;font-size:11px;font-weight:600;border:1px solid transparent;white-space:nowrap;margin-right:4px}
  .pill-ro{color:var(--ok);background:var(--ok-soft);border-color:var(--ok-line)}
  .pill-dest{color:var(--warn);background:var(--warn-soft);border-color:color-mix(in srgb,var(--warn) 30%,transparent)}
  .pill-open{color:var(--fg-muted);background:var(--well);border-color:var(--line-strong)}
  .badge{display:inline-flex;align-items:center;gap:6px;padding:3px 10px;border-radius:999px;font-size:12px;font-weight:600}
  .badge-on{color:var(--ok);background:var(--ok-soft);border:1px solid var(--ok-line)}
  .badge-off{color:var(--fg-muted);background:var(--well);border:1px solid var(--line-strong)}

  /* ---- Buttons ---- */
  .btn{font:inherit;font-size:12.5px;font-weight:550;padding:7px 13px;border-radius:8px;
       border:1px solid var(--line-strong);background:var(--surface);color:var(--fg);cursor:pointer;
       transition:background .12s,border-color .12s,color .12s;white-space:nowrap;display:inline-flex;align-items:center;gap:6px}
  .btn:hover{background:var(--well)}
  .btn-sm{padding:5px 10px;font-size:12px}
  .btn-ghost{border-color:transparent;background:transparent;color:var(--fg-muted)}
  .btn-ghost:hover{background:var(--well);color:var(--fg)}
  .btn-primary{background:var(--accent);border-color:var(--accent);color:var(--accent-fg)}
  .btn-primary:hover{background:var(--accent-hover);border-color:var(--accent-hover)}
  .btn-danger{background:var(--danger-soft);border-color:transparent;color:var(--danger)}
  .btn-danger:hover{background:var(--danger);color:#fff}
  .btn-icon{width:32px;height:32px;padding:0;justify-content:center;color:var(--fg-muted)}
  .btn-icon:hover{color:var(--fg)}
  .btn-icon svg{width:16px;height:16px;display:block}
  .btn:disabled{opacity:.45;cursor:default}

  /* ---- Switch (theme-aware high-contrast track & knob) ---- */
  .switch{display:inline-flex;align-items:center;gap:10px;cursor:pointer;user-select:none;min-width:0}
  .switch input{position:absolute;opacity:0;width:0;height:0}
  .switch .track{position:relative;flex:none;width:36px;height:20px;border-radius:999px;background:var(--line-strong);transition:background .15s}
  .switch .track::after{content:"";position:absolute;top:2px;left:2px;width:16px;height:16px;border-radius:50%;
                        background:var(--switch-knob);box-shadow:0 1px 2px rgba(0,0,0,.22);transition:transform .15s}
  .switch input:checked+.track{background:var(--switch-on)}
  .switch input:checked+.track::after{transform:translateX(16px)}
  .switch-text{display:flex;flex-direction:column;line-height:1.35}
  .switch-title{font-size:13.5px;font-weight:600}
  .switch-desc{font-size:12px;color:var(--fg-muted)}

  /* ---- Forms ---- */
  input[type=text],input[type=number],textarea,select{font:inherit;font-size:13px;padding:7px 11px;border-radius:8px;
                   border:1px solid var(--line-strong);background:var(--surface);color:var(--fg);min-width:0}
  input[type=text]:focus,input[type=number]:focus,textarea:focus,select:focus{outline:none;border-color:var(--blue);box-shadow:0 0 0 3px var(--blue-soft)}
  input[type=text]::placeholder,input[type=number]::placeholder,textarea::placeholder{color:var(--fg-faint)}
  textarea{width:100%;resize:vertical;line-height:1.45;font-family:var(--mono);font-size:12.5px}
  .row{display:flex;gap:8px;flex-wrap:wrap;align-items:center}
  .field{display:flex;flex-direction:column;gap:5px}
  .field label{font-size:12px;font-weight:600;color:var(--fg-muted)}

  /* ---- Modal (Profile editor) ---- */
  .modal-bg{position:fixed;inset:0;background:rgba(15,17,23,.48);display:none;align-items:center;justify-content:center;z-index:90;padding:16px}
  .modal-bg.open{display:flex}
  .modal{background:var(--surface);border:1px solid var(--line);border-radius:14px;box-shadow:var(--shadow-lg);
         width:540px;max-width:100%;max-height:90vh;overflow-y:auto;display:flex;flex-direction:column}
  .modal-h{display:flex;align-items:center;justify-content:space-between;padding:15px 18px;border-bottom:1px solid var(--line)}
  .modal-h h3{margin:0;font-size:15px;font-weight:650}
  .modal-b{padding:18px;display:flex;flex-direction:column;gap:14px}
  .modal-f{padding:13px 18px;border-top:1px solid var(--line);background:var(--surface-2);display:flex;justify-content:space-between;align-items:center;gap:10px}

  /* ---- Fold & Toast ---- */
  details.ro{margin-top:12px;border-top:1px solid var(--line);padding-top:10px}
  details.ro>summary{cursor:pointer;font-size:12.5px;color:var(--fg-muted);list-style:none;display:flex;align-items:center;gap:8px}
  details.ro>summary::-webkit-details-marker{display:none}
  details.ro>summary::before{content:"";width:6px;height:6px;border-right:1.6px solid currentColor;border-bottom:1.6px solid currentColor;transform:rotate(-45deg);transition:transform .15s}
  details.ro[open]>summary::before{transform:rotate(45deg)}
  details.ro table{margin-top:10px}
  .toast{font-size:12.5px;min-height:18px}
  .toast.ok{color:var(--ok)}
  .toast.err{color:var(--danger)}

  @media (max-width:860px){
    .shell{grid-template-columns:1fr}
    .sidebar{position:static;height:auto;border-right:none;border-bottom:1px solid var(--line);flex-direction:row;flex-wrap:wrap;align-items:center;gap:8px;padding:10px 14px}
    .nav-group{flex-direction:row;flex-wrap:wrap;align-items:center}
    .nav-label,.sidebar-foot{display:none}
    .kpi-grid{grid-template-columns:repeat(2,1fr)}
    .agent-row{grid-template-columns:1fr;gap:10px}
    .model-btn{max-width:none;width:100%}
    .topbar,.content{padding-left:16px;padding-right:16px}
  }
</style>
</head>
<body>
<div class="shell">
  <aside class="sidebar">
    <div class="brand">
      <img src="/icon.png" alt="">
      <span class="brand-title">{{.name}}</span>
      <span class="brand-ver">v{{.version}}</span>
    </div>

    <div class="nav-group">
      <div class="nav-label">使用</div>
      <button class="nav-item active" data-view="agents"><span class="nav-ico">&gt;_</span>Agent 与模型<span class="nav-count" id="nav-cnt-agents"></span></button>
      <button class="nav-item" data-view="workspaces"><span class="nav-ico">&#9633;</span>工作区<span class="nav-count" id="nav-cnt-ws"></span></button>
      <button class="nav-item" data-view="overview"><span class="nav-ico">&#9673;</span>连接与概览</button>
    </div>

    <div class="nav-group">
      <div class="nav-label">配置</div>
      <button class="nav-item" data-view="prompts"><span class="nav-ico">&#9998;</span>提示词与指令</button>
      <button class="nav-item" data-view="security"><span class="nav-ico">&#9881;</span>工具与安全<span class="nav-count" id="nav-cnt-tools"></span></button>
    </div>

    <div class="nav-group">
      <div class="nav-label">观测</div>
      <button class="nav-item" data-view="jobs"><span class="nav-ico">&#9654;</span>后台任务<span class="nav-count" id="nav-cnt-jobs"></span></button>
    </div>

    <div class="sidebar-foot">
      <div class="status-pill">
        <span class="dot" id="dot"></span>
        <span id="sidebar-status">运行中</span>
      </div>
    </div>
  </aside>

  <div class="main">
    <header class="topbar">
      <div class="crumb"><span id="crumb-group">使用</span> / <strong id="crumb-title">Agent 与模型</strong></div>
      <div class="topbar-actions">
        <label class="switch" id="funnel-wrap" title="通过 Tailscale Funnel 发布到公网">
          <input type="checkbox" id="funnel-toggle">
          <span class="track"></span>
          <span class="muted" id="funnel-label">公网访问</span>
        </label>
        <button class="btn btn-sm" id="btn-copy">复制 MCP 地址</button>
        <button class="btn btn-ghost btn-icon" id="btn-theme" title="主题：跟随系统" aria-label="切换主题"></button>
      </div>
    </header>

    <main class="content">
      <!-- ===== VIEW: AGENTS & MODELS ===== -->
      <section class="view active" id="view-agents">
        <p class="page-intro">
          这里管理本机 CLI Agent 及其<strong>默认模型</strong>；主 Agent 调用 <code>shell</code> 时，也可以直接传入 <code>model</code> 参数，动态调用 Magpie 网关里的任意模型。
        </p>
        <div class="toolbar">
          <div class="row">
            <span class="badge badge-off" id="magpie-badge">Magpie 检测中…</span>
            <span class="toast" id="profiles-msg"></span>
          </div>
          <div class="row">
            <button class="btn btn-sm" id="btn-magpie-refresh">刷新 Magpie 模型</button>
            <button class="btn btn-primary btn-sm" id="btn-profile-new">+ 新建配置</button>
          </div>
        </div>
        <div class="agent-list" id="agent-list"></div>
      </section>

      <!-- ===== VIEW: WORKSPACES ===== -->
      <section class="view" id="view-workspaces">
        <p class="page-intro">配置允许 MCP 工具访问的本地目录边界，以及 Agent 访问工作区外部文件与动态注册工作区的权限策略。</p>
        <section class="card">
          <div class="card-h"><h2>已配置工作区</h2><span class="toast" id="ws-msg"></span></div>
          <div class="card-b">
            <table class="tbl" id="workspaces">
              <thead><tr><th>名称</th><th>路径</th><th class="col-actions"></th></tr></thead>
              <tbody></tbody>
            </table>
            <div class="row" style="margin-top:14px">
              <input type="text" id="ws-name" placeholder="名称（可选，默认取目录名）" style="width:190px">
              <input type="text" id="ws-path" placeholder="D:\path\to\project" style="flex:1;min-width:240px">
              <button class="btn" id="btn-ws-pick">选择文件夹…</button>
              <button class="btn btn-primary" id="btn-ws-add">添加工作区</button>
            </div>
          </div>
        </section>
        <section class="card">
          <div class="card-h"><h2>工作区权限策略</h2><span class="toast" id="ws-policy-msg"></span></div>
          <div class="card-b" style="display:flex;flex-direction:column;gap:14px">
            <label class="switch">
              <input type="checkbox" id="opt-allow-external">
              <span class="track"></span>
              <span class="switch-text">
                <span class="switch-title">允许 Agent 访问工作区外部文件</span>
                <span class="switch-desc">开启后，read / apply_patch / search_code / shell 可访问任意外部绝对路径；仍禁止访问 .runtime 控制文件、任意 .git 目录及删除工作区外文件。默认关闭。</span>
              </span>
            </label>
            <label class="switch">
              <input type="checkbox" id="opt-allow-agent-add-ws">
              <span class="track"></span>
              <span class="switch-text">
                <span class="switch-title">允许 Agent 自行添加工作区</span>
                <span class="switch-desc">开启后，Agent 可通过 workspace_info(add_path=..., add_name=...) 动态注册新工作区并持久化到 workspaces.json。默认开启。</span>
              </span>
            </label>
          </div>
        </section>
      </section>

      <!-- ===== VIEW: OVERVIEW ===== -->
      <section class="view" id="view-overview">
        <div class="kpi-grid">
          <div class="kpi"><span class="kpi-k">运行时长</span><span class="kpi-v" id="m-uptime">—</span></div>
          <div class="kpi"><span class="kpi-k">MCP 工具数</span><span class="kpi-v" id="m-tools">—</span></div>
          <div class="kpi"><span class="kpi-k">默认 Shell</span><span class="kpi-v" id="m-shell">—</span></div>
          <div class="kpi"><span class="kpi-k">Magpie 模型</span><span class="kpi-v" id="m-magpie">—</span></div>
        </div>

        <section class="card">
          <div class="card-h"><h2>公网接入与连接信息</h2><span class="badge badge-off" id="tunnel-badge">未知</span></div>
          <div class="card-b">
            <dl class="kv" id="kv-connection"></dl>
            <details class="ro" id="tunnel-raw-wrap" style="display:none">
              <summary>查看 Tailscale 原始诊断输出</summary>
              <pre id="tunnel-raw" style="margin:10px 0 0;padding:10px 12px;border-radius:8px;background:var(--well);border:1px solid var(--line);font-family:var(--mono);font-size:12px;overflow:auto;white-space:pre-wrap"></pre>
            </details>
          </div>
        </section>

        <section class="card">
          <div class="card-h"><h2>MCP 网络与公网接入通道</h2><span class="toast" id="net-msg"></span></div>
          <div class="card-b" style="display:flex;flex-direction:column;gap:12px">
            <div class="row">
              <div class="field" style="width:260px">
                <label for="net-mode">公网接入方式</label>
                <select id="net-mode">
                  <option value="tailscale">Tailscale Funnel（自动托管）</option>
                  <option value="custom">自定义公网入口（Cloudflare Tunnel / 反代）</option>
                  <option value="local">仅本机（禁用公网地址）</option>
                </select>
              </div>
              <div class="field" id="net-custom-wrap" style="flex:1;min-width:260px">
                <label for="net-custom-url">自定义公网根地址</label>
                <input type="text" id="net-custom-url" placeholder="https://mcp.example.com" style="font-family:var(--mono)">
              </div>
            </div>
            <div class="muted" id="net-mode-hint">选择自定义入口时，请将 Cloudflare Tunnel / ngrok / Nginx 反向代理到本机监听地址，再填入公网根 URL（不含 /mcp/...）。</div>
            <div class="row">
              <button class="btn btn-primary btn-sm" id="btn-save-network">保存网络配置</button>
            </div>
          </div>
        </section>

        <section class="card">
          <div class="card-h"><h2>大文件与图片通道（/blob）</h2><span class="toast" id="media-msg"></span></div>
          <div class="card-b" style="display:flex;flex-direction:column;gap:12px">
            <div class="field">
              <label for="media-blob-url">独立下载通道根地址（可选）</label>
              <input type="text" id="media-blob-url" placeholder="留空则默认复用上方 MCP 公网入口（例如 https://blob.example.com）" style="font-family:var(--mono)">
            </div>
            <div class="row">
              <div class="field" style="width:170px">
                <label for="media-ttl">临时链接有效期（秒）</label>
                <input type="number" id="media-ttl" min="15" max="600" step="5" value="60">
              </div>
              <div class="field" style="width:170px">
                <label for="media-uses">单链接最大下载次数</label>
                <input type="number" id="media-uses" min="1" max="5" step="1" value="1">
              </div>
              <div class="field" style="width:200px">
                <label for="media-inline">图片内联阈值（KiB，0=全走链接）</label>
                <input type="number" id="media-inline" min="0" max="8192" step="256" value="3072">
              </div>
            </div>
            <div class="muted">大于内联阈值的图片以及 MP4 / WebM / PDF 文件会签发一次性 /blob 临时下载链接，立即生效无需重启。</div>
            <div class="row">
              <button class="btn btn-primary btn-sm" id="btn-save-media">保存媒体通道配置</button>
            </div>
          </div>
        </section>

        <section class="card">
          <div class="card-h"><h2>OAuth 接入（MCP Authorization）</h2><span class="toast" id="oauth-pairing-msg"></span><span class="muted">.runtime/oauth.json</span></div>
          <div class="card-b" style="display:flex;flex-direction:column;gap:14px">
            <div class="row" style="justify-content:space-between;align-items:center;padding:10px 12px;border-radius:8px;background:var(--well);border:1px solid var(--line)">
              <div style="display:flex;flex-direction:column;gap:6px">
                <label class="switch">
                  <input type="checkbox" id="opt-require-pairing-window">
                  <span class="track"></span>
                  <span class="switch-text">
                    <span class="switch-title">公网配对锁（平时锁死 /oauth/register 与 /oauth/authorize）</span>
                    <span class="switch-desc">开启后，公网访问配对入口默认返回 403，仅在点击「开放公网配对」后的 5 分钟内放行（本机回环与已授权客户端刷新/调用不受影响）。</span>
                  </span>
                </label>
                <div class="row" style="gap:8px">
                  <span class="badge badge-off" id="oauth-window-badge">公网配对：已锁定</span>
                </div>
              </div>
              <div class="row">
                <button class="btn btn-primary btn-sm" id="btn-oauth-window-open">开放公网配对（5 分钟）</button>
                <button class="btn btn-sm" id="btn-oauth-window-close" style="display:none">立即锁定</button>
              </div>
            </div>
            <div class="row" style="justify-content:space-between;align-items:flex-start">
              <div>
                <div class="muted" style="margin-bottom:6px">当前 6 位配对码（有效期约 5 分钟，提交后即失效）</div>
                <div class="row" style="gap:12px">
                  <code id="oauth-pairing-code" style="font-size:26px;letter-spacing:8px;padding:6px 14px">—</code>
                  <span class="badge badge-off" id="oauth-pairing-countdown">—</span>
                </div>
                <div class="muted" id="oauth-pairing-hint" style="margin-top:6px">在授权页输入此码即可批准客户端；重新生成会立即轮换。</div>
              </div>
              <div class="row">
                <button class="btn btn-sm" id="btn-oauth-regenerate">重新生成配对码</button>
                <button class="btn btn-sm" id="btn-oauth-copy-endpoint">复制 OAuth MCP 地址</button>
              </div>
            </div>
            <div class="row" style="justify-content:space-between">
              <div>
                <div class="muted" style="margin-bottom:6px">OAuth MCP 端点</div>
                <code id="oauth-endpoint">—</code>
              </div>
              <div class="muted" style="max-width:340px;text-align:right">支持 RFC 7591 动态注册、PKCE S256、6 位配对码授权与刷新令牌轮换。</div>
            </div>
            <div class="row" style="justify-content:space-between;align-items:center;padding:8px 12px;border-radius:8px;background:var(--well);border:1px solid var(--line)">
              <div>
                <div style="font-weight:500">新授权默认有效期（刷新令牌）</div>
                <div class="muted">控制新配对客户端的刷新令牌闲置到期时间；access_token 仍为 1 小时并由客户端自动静默刷新。已有授权可在下表单独调整。</div>
              </div>
              <select id="oauth-default-grant-ttl" style="padding:6px 10px;border-radius:6px;border:1px solid var(--line);background:var(--card);color:var(--ink)">
                <option value="0">无限（永不过期）</option>
                <option value="30">30 天</option>
                <option value="7">7 天</option>
                <option value="1">1 天</option>
              </select>
            </div>
            <div>
              <div class="muted" style="margin-bottom:6px">已授权的 OAuth 客户端 / 授权</div>
              <table class="tbl" id="oauth-grants">
                <thead><tr><th>客户端</th><th>授权时间</th><th>最近使用</th><th>有效期</th><th>刷新令牌到期</th><th class="col-actions"></th></tr></thead>
                <tbody></tbody>
              </table>
            </div>
          </div>
        </section>

        <section class="card">
          <div class="card-h"><h2>访问密钥</h2><span class="toast" id="legacy-key-msg"></span><span class="muted">.runtime/secret.key</span></div>
          <div class="card-b" style="display:flex;flex-direction:column;gap:14px">
            <label class="switch">
              <input type="checkbox" id="opt-allow-legacy-key">
              <span class="track"></span>
              <span class="switch-text">
                <span class="switch-title">允许旧 URL 密钥接入（/mcp/&lt;key&gt;）</span>
                <span class="switch-desc">关闭后 /mcp/&lt;key&gt; 直接返回 404，仅允许 OAuth 接入（/mcp、/.well-known/*、/oauth/*、/blob/* 不受影响）。</span>
              </span>
            </label>
            <div class="muted" id="legacy-key-disabled-note" style="display:none;padding:8px 10px;border-radius:8px;background:var(--well);border:1px solid var(--line)">已关闭所有 /mcp/&lt;token&gt; 路径鉴权（含旧 URL 密钥与命名客户端），当前仅允许通过 OAuth 2.1（/mcp）接入。</div>
            <div class="row" id="legacy-key-area" style="justify-content:space-between">
              <div>
                <code id="key-masked">—</code>
                <div class="muted" style="margin-top:4px">重置密钥后，所有已连接的旧密钥客户端需要重新粘贴新的密钥地址。</div>
              </div>
              <div class="row">
                <button class="btn btn-sm" id="btn-copy-legacy-endpoint">复制密钥地址</button>
                <button class="btn btn-danger btn-sm" id="btn-rotate">重置密钥</button>
              </div>
            </div>
          </div>
        </section>

        <section class="card" id="card-autostart">
          <div class="card-h"><h2>系统启动</h2><span class="toast" id="autostart-msg"></span></div>
          <div class="card-b">
            <label class="switch">
              <input type="checkbox" id="opt-autostart">
              <span class="track"></span>
              <span class="switch-text">
                <span class="switch-title">Windows 开机自启动</span>
                <span class="switch-desc">写入当前用户注册表 HKCU\Software\Microsoft\Windows\CurrentVersion\Run（无需管理员权限），沿用当前程序路径与 --listen / --root / --tray 参数。</span>
              </span>
            </label>
          </div>
        </section>
      </section>

      <!-- ===== VIEW: PROMPTS ===== -->
      <section class="view" id="view-prompts">
        <p class="page-intro">预置开关与自定义提示词会在下次 MCP <code>initialize</code> 握手时生效，无需重启服务。</p>
        <section class="card">
          <div class="card-h"><h2>预置提示词开关</h2><span class="toast" id="prompt-msg"></span></div>
          <div class="card-b">
            <div id="prompt-presets" style="display:flex;flex-direction:column;gap:14px"></div>
          </div>
        </section>
        <section class="card">
          <div class="card-h"><h2>自定义指令</h2><span class="muted">追加到 initialize instructions</span></div>
          <div class="card-b" style="display:flex;flex-direction:column;gap:10px">
            <textarea id="opt-custom-prompt" rows="5" placeholder="例如：修改代码后总是跑 go test；优先使用 omp 或 codex-astra-6.3-low 作为子代理…"></textarea>
            <div class="row">
              <button class="btn btn-primary btn-sm" id="btn-save-prompt">保存自定义指令</button>
              <button class="btn btn-sm" id="btn-clear-prompt">清空</button>
            </div>
          </div>
        </section>
      </section>

      <!-- ===== VIEW: SECURITY & TOOLS ===== -->
      <section class="view" id="view-security">
        <section class="card">
          <div class="card-h"><h2>本地服务集成（Everything / Magpie）</h2><span class="toast" id="int-msg"></span></div>
          <div class="card-b" style="display:flex;flex-direction:column;gap:12px">
            <div class="field">
              <label for="int-everything-url">Everything HTTP 服务地址（供 <code>find_files</code> 使用，留空则禁用并隐藏该工具）</label>
              <input type="text" id="int-everything-url" placeholder="http://127.0.0.1:23333">
            </div>
            <div class="field">
              <label for="int-magpie-url">Magpie 模型网关地址（供 <code>list_models</code> 与模型选择器使用，留空则禁用）</label>
              <input type="text" id="int-magpie-url" placeholder="http://127.0.0.1:3425">
            </div>
            <div class="row" style="justify-content:space-between">
              <span class="muted">保存后立即热更新，无需重启服务；配置持久化到 <code>.runtime/settings.json</code>。</span>
              <button class="btn btn-primary btn-sm" id="btn-save-integrations">保存集成配置</button>
            </div>
          </div>
        </section>

        <section class="card">
          <div class="card-h"><h2>出站脱敏</h2><span class="muted">立即生效，无需重启</span></div>
          <div class="card-b">
            <label class="switch">
              <input type="checkbox" id="opt-redact">
              <span class="track"></span>
              <span class="switch-text">
                <span class="switch-title">对工具输出中的凭据自动脱敏</span>
                <span class="switch-desc">在结果离开本机前遮蔽 API Key、Token 和私钥块（默认关闭）。</span>
              </span>
            </label>
          </div>
        </section>

        <section class="card">
          <div class="card-h"><h2>MCP 工具与确认卡</h2><span class="muted" id="tools-summary"></span></div>
          <div class="card-b">
            <table class="tbl" id="tools-writable">
              <thead><tr><th>工具</th><th>属性</th><th>审批确认卡</th><th>用途</th></tr></thead>
              <tbody></tbody>
            </table>
            <details class="ro">
              <summary>只读工具（默认免确认）</summary>
              <table class="tbl" id="tools-readonly">
                <thead><tr><th>工具</th><th>属性</th><th>用途</th></tr></thead>
                <tbody></tbody>
              </table>
            </details>
          </div>
        </section>
      </section>

      <!-- ===== VIEW: JOBS ===== -->
      <section class="view" id="view-jobs">
        <section class="card">
          <div class="card-h">
            <h2>后台任务</h2>
            <div class="row">
              <span class="toast" id="jobs-msg"></span>
              <button class="btn btn-danger btn-sm" id="btn-cancel-all">停止全部运行中任务</button>
            </div>
          </div>
          <div class="card-b">
            <table class="tbl" id="jobs">
              <thead><tr><th>ID</th><th>状态</th><th>退出码</th><th>开始时间</th><th>命令</th><th class="col-actions"></th></tr></thead>
              <tbody></tbody>
            </table>
          </div>
        </section>
      </section>
    </main>
  </div>
</div>

<!-- ===== Searchable Magpie Model Picker Popover ===== -->
<div class="popover" id="model-popover">
  <div class="popover-head">
    <input type="text" id="popover-search" placeholder="搜索 Magpie 模型（id / 名称 / 路由组）…">
  </div>
  <div class="popover-list" id="popover-list"></div>
  <div class="popover-foot">
    <input type="text" id="popover-custom" placeholder="或直接输入自定义模型 ID">
    <button class="btn btn-primary btn-sm" id="popover-custom-apply">使用</button>
  </div>
</div>

<!-- ===== Profile Edit / Create Modal ===== -->
<div class="modal-bg" id="profile-modal-bg">
  <div class="modal">
    <div class="modal-h">
      <h3 id="pm-title">编辑 Agent 配置</h3>
      <button class="btn btn-ghost btn-sm" id="pm-close">✕</button>
    </div>
    <div class="modal-b">
      <div class="row">
        <div class="field" style="flex:1">
          <label for="pm-name">配置名称（profile）</label>
          <input type="text" id="pm-name" placeholder="例如 codex-astra-6.3-low">
        </div>
        <div class="field" style="width:160px">
          <label for="pm-backend">Backend</label>
          <input type="text" id="pm-backend" placeholder="omp / codex / pi / opencode">
        </div>
      </div>
      <div class="row">
        <div class="field" style="flex:1">
          <label for="pm-model">默认模型 ID</label>
          <input type="text" id="pm-model" placeholder="例如 gpt-6.3-astra 或 office/group/qwen4-35b-a3b" style="font-family:var(--mono)">
        </div>
        <div class="field" style="width:160px">
          <label for="pm-effort">默认思考强度</label>
          <select id="pm-effort" style="width:100%;padding:7px 8px;border-radius:6px;border:1px solid var(--line);background:var(--card);color:var(--ink)">
            <option value="">默认（不指定）</option>
            <option value="off">off</option>
            <option value="minimal">minimal</option>
            <option value="low">low</option>
            <option value="medium">medium</option>
            <option value="high">high</option>
            <option value="xhigh">xhigh</option>
            <option value="max">max</option>
            <option value="auto">auto</option>
          </select>
        </div>
      </div>
      <div class="field">
        <label for="pm-command">命令模板（每行一个参数，支持 {model}、{prompt}、{dsh_model_patch}、{reasoning_effort}）</label>
        <textarea id="pm-command" rows="5" placeholder="codex&#10;exec&#10;--ephemeral&#10;--full-auto&#10;-m&#10;{model}&#10;-c&#10;model_reasoning_effort=low&#10;{prompt}"></textarea>
      </div>
      <div class="field">
        <label for="pm-tags">标签（逗号分隔）</label>
        <input type="text" id="pm-tags" placeholder="coding, fast, default">
      </div>
      <div class="field">
        <label for="pm-desc">说明</label>
        <input type="text" id="pm-desc" placeholder="简述适用场景，展示给主 Agent 参考">
      </div>
      <div class="toast" id="pm-err"></div>
    </div>
    <div class="modal-f">
      <button class="btn btn-danger btn-sm" id="pm-delete" style="display:none">删除配置</button>
      <div class="row" style="margin-left:auto">
        <button class="btn btn-sm" id="pm-cancel">取消</button>
        <button class="btn btn-primary btn-sm" id="pm-save">保存</button>
      </div>
    </div>
  </div>
</div>

<script>
(function () {
  try {
    var t = localStorage.getItem('ui-theme');
    if (t === 'light' || t === 'dark') { document.documentElement.dataset.theme = t; }
  } catch (e) {}
})();

var $ = function (id) { return document.getElementById(id); };
var UI_HEADERS = { 'Content-Type': 'application/json', 'X-Local-UI': '1' };
var lastState = null;
var magpieCatalog = { connected: false, total: 0, models: [] };
var popoverProfile = null;
var editingProfileName = null;

var VIEW_META = {
  agents:     ['使用', 'Agent 与模型'],
  workspaces: ['使用', '工作区'],
  overview:   ['使用', '连接与概览'],
  prompts:    ['配置', '提示词与指令'],
  security:   ['配置', '工具与安全'],
  jobs:       ['观测', '后台任务']
};

function switchView(name) {
  if (!VIEW_META[name]) { name = 'agents'; }
  document.querySelectorAll('.nav-item').forEach(function (b) {
    b.classList.toggle('active', b.getAttribute('data-view') === name);
  });
  document.querySelectorAll('.view').forEach(function (v) {
    v.classList.toggle('active', v.id === 'view-' + name);
  });
  $('crumb-group').textContent = VIEW_META[name][0];
  $('crumb-title').textContent = VIEW_META[name][1];
  try { localStorage.setItem('ui-view', name); } catch (e) {}
  if (name === 'overview') { loadOAuth(); }
}

var THEMES = ['auto', 'light', 'dark'];
var THEME_ICONS = {
  auto:  '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><rect x="3" y="4" width="18" height="12" rx="2"/><path d="M8 20h8M12 16v4"/></svg>',
  light: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><circle cx="12" cy="12" r="4"/><path d="M12 2v2M12 20v2M4.93 4.93l1.41 1.41M17.66 17.66l1.41 1.41M2 12h2M20 12h2M4.93 19.07l1.41-1.41M17.66 6.34l1.41-1.41"/></svg>',
  dark:  '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79z"/></svg>'
};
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
  var label = t === 'auto' ? '主题：跟随系统' : (t === 'light' ? '主题：浅色' : '主题：深色');
  btn.innerHTML = THEME_ICONS[t] || THEME_ICONS.auto;
  btn.title = label + '（点击切换）';
  btn.setAttribute('aria-label', label);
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
  if (!n) { return; }
  n.textContent = msg || '';
  n.className = 'toast ' + (msg ? (ok ? 'ok' : 'err') : '');
}
function fmtCtx(n) {
  if (!n) { return ''; }
  if (n >= 1000000) { return (n / 1000000).toFixed(1).replace(/\.0$/, '') + 'M'; }
  if (n >= 1000) { return Math.round(n / 1000) + 'k'; }
  return String(n);
}
function badgeClass(backend) {
  var b = (backend || '').toLowerCase();
  if (b === 'omp') { return 'bg-omp'; }
  if (b === 'codex') { return 'bg-codex'; }
  if (b === 'pi') { return 'bg-pi'; }
  if (b === 'opencode' || b === 'openchamber') { return 'bg-opencode'; }
  return 'bg-default';
}
function badgeShort(backend) {
  var b = (backend || '').toLowerCase();
  if (b === 'codex') { return 'CDX'; }
  if (b === 'opencode') { return 'OC'; }
  if (b.length <= 3) { return b.toUpperCase() || 'AGT'; }
  return b.slice(0, 3).toUpperCase();
}
function pillHints(t) {
  var frag = document.createDocumentFragment();
  if (t.read_only) { frag.appendChild(el('span', '只读', 'pill pill-ro')); }
  if (t.destructive) { frag.appendChild(el('span', '写入/执行', 'pill pill-dest')); }
  if (t.open_world) { frag.appendChild(el('span', '外部交互', 'pill pill-open')); }
  return frag;
}

function render(s) {
  lastState = s;
  $('m-uptime').textContent = s.uptime || '—';
  $('m-tools').textContent = String((s.tools || []).length);
  $('m-shell').textContent = s.shell || '—';
  $('m-magpie').textContent = (s.magpie && s.magpie.connected) ? String(s.magpie.total) : '离线';

  $('nav-cnt-agents').textContent = String((s.profile_details || []).length);
  $('nav-cnt-ws').textContent = String((s.workspaces || []).length);
  $('nav-cnt-tools').textContent = String((s.tools || []).length);
  var runningJobs = (s.jobs || []).filter(function (j) { return j.status === 'running'; }).length;
  $('nav-cnt-jobs').textContent = runningJobs > 0 ? String(runningJobs) : '';

  var tunnel = s.tunnel;
  var net = s.network || { public_mode: 'tailscale', custom_public_url: '' };
  var media = s.media || { blob_public_url: '', blob_ttl_sec: 60, blob_max_uses: 1, inline_image_kib: 3072 };
  var funnelOn = !!(tunnel && tunnel.enabled);
  var effPub = s.effective_public_url || '';
  var modeLabel = net.public_mode === 'custom' ? '自定义公网入口' : (net.public_mode === 'local' ? '仅本机' : 'Tailscale Funnel');
  var hasPublic = !!effPub;

  $('dot').className = 'dot';
  $('sidebar-status').textContent = hasPublic ? ('运行中 · ' + (net.public_mode === 'custom' ? '自定义公网' : '已发布公网')) : '运行中 · 仅本机';
  $('funnel-toggle').checked = funnelOn;
  $('funnel-label').textContent = funnelOn ? 'Funnel：已开启' : 'Funnel：已关闭';
  $('funnel-wrap').style.display = net.public_mode === 'tailscale' ? '' : 'none';
  $('tunnel-badge').textContent = hasPublic ? ('已生效 · ' + modeLabel) : ('未发布 · ' + modeLabel);
  $('tunnel-badge').className = 'badge ' + (hasPublic ? 'badge-on' : 'badge-off');

  var mb = $('magpie-badge');
  if (s.magpie && s.magpie.connected) {
    mb.textContent = 'Magpie 已接入 · ' + s.magpie.total + ' 个可用模型';
    mb.className = 'badge badge-on';
  } else {
    mb.textContent = 'Magpie 未连接' + (s.magpie && s.magpie.error ? '（' + s.magpie.error + '）' : '');
    mb.className = 'badge badge-off';
  }

  renderConnection(s, tunnel, net, media);
  $('key-masked').textContent = s.key_masked || '—';
  if (s.oauth_endpoint && $('oauth-endpoint')) { $('oauth-endpoint').textContent = s.oauth_endpoint; }
  renderAgents(s.profile_details || []);
  renderWorkspaces(s.workspaces || []);
  renderTools(s.tools || []);
  renderJobs(s.jobs || []);

  if (s.settings) {
    $('opt-redact').checked = s.settings.redact_output !== false;
    if ($('opt-allow-external')) {
      $('opt-allow-external').checked = !!s.settings.allow_external_paths;
    }
    if ($('opt-allow-agent-add-ws')) {
      $('opt-allow-agent-add-ws').checked = s.settings.allow_agent_add_workspace !== false;
    }
    var legacyOn = s.settings.allow_legacy_url_key !== false;
    if ($('opt-allow-legacy-key')) {
      $('opt-allow-legacy-key').checked = legacyOn;
    }
    if ($('legacy-key-area')) {
      $('legacy-key-area').style.opacity = legacyOn ? '' : '0.45';
      $('legacy-key-area').style.pointerEvents = legacyOn ? '' : 'none';
    }
    if ($('legacy-key-disabled-note')) {
      $('legacy-key-disabled-note').style.display = legacyOn ? 'none' : '';
    }
    if ($('btn-copy-legacy-endpoint')) {
      $('btn-copy-legacy-endpoint').style.display = legacyOn ? '' : 'none';
    }
    if ($('opt-autostart')) {
      $('opt-autostart').checked = !!s.settings.autostart;
    }
    var reqWin = s.settings.require_pairing_window !== false;
    if ($('opt-require-pairing-window')) {
      $('opt-require-pairing-window').checked = reqWin;
    }
    if ($('oauth-default-grant-ttl')) {
      var defTTL = typeof s.settings.oauth_default_grant_ttl_days === 'number' ? s.settings.oauth_default_grant_ttl_days : 0;
      $('oauth-default-grant-ttl').value = String(defTTL);
    }
    var wb = $('oauth-window-badge');
    var pw = s.pairing_window || {};
    if (wb) {
      if (!reqWin) {
        wb.textContent = '公网配对：常开（未启用配对锁）';
        wb.className = 'badge badge-on';
      } else if (pw.open) {
        wb.textContent = '公网配对：已开放 · 剩余 ' + fmtRemain(pw.remaining_sec || 0);
        wb.className = 'badge badge-on';
      } else {
        wb.textContent = '公网配对：已锁定';
        wb.className = 'badge badge-off';
      }
    }
    if ($('btn-oauth-window-open')) {
      $('btn-oauth-window-open').style.display = reqWin ? '' : 'none';
    }
    if ($('btn-oauth-window-close')) {
      $('btn-oauth-window-close').style.display = (reqWin && pw.open) ? '' : 'none';
    }
  }
  if ($('card-autostart')) {
    $('card-autostart').style.display = (s.autostart_supported === false) ? 'none' : '';
  }
  renderPromptPresets(s.prompt_presets || []);
  var cpEl = $('opt-custom-prompt');
  if (cpEl && !window._customPromptDirty && document.activeElement !== cpEl) {
    cpEl.value = s.custom_prompt || '';
  }
  if (!window._netDirty && document.activeElement !== $('net-mode') && document.activeElement !== $('net-custom-url')) {
    $('net-mode').value = net.public_mode || 'tailscale';
    $('net-custom-url').value = net.custom_public_url || '';
    syncNetModeUI();
  }
  if (!window._mediaDirty && document.activeElement !== $('media-blob-url') && document.activeElement !== $('media-ttl') && document.activeElement !== $('media-uses') && document.activeElement !== $('media-inline')) {
    $('media-blob-url').value = media.blob_public_url || '';
    $('media-ttl').value = String(media.blob_ttl_sec || 60);
    $('media-uses').value = String(media.blob_max_uses || 1);
    $('media-inline').value = String(media.inline_image_kib !== undefined ? media.inline_image_kib : 3072);
  }
  var integ = s.integrations || {};
  if (!window._intDirty && $('int-everything-url') && $('int-magpie-url') && document.activeElement !== $('int-everything-url') && document.activeElement !== $('int-magpie-url')) {
    $('int-everything-url').value = integ.everything_url || '';
    $('int-magpie-url').value = integ.magpie_url || '';
  }
}

function syncNetModeUI() {
  var m = $('net-mode').value;
  $('net-custom-wrap').style.display = (m === 'custom') ? '' : 'none';
  if (m === 'tailscale') {
    $('net-mode-hint').textContent = '由本机自动托管 Tailscale Funnel，可通过顶部开关随时启停公网转发。';
  } else if (m === 'custom') {
    $('net-mode-hint').textContent = '将 Cloudflare Tunnel / ngrok / Nginx 等反向代理指向本机监听地址后，在此填入公网根 URL（不含 /mcp/...）。';
  } else {
    $('net-mode-hint').textContent = '仅在本机回环地址提供服务，不会向外暴露公网 MCP 或 /blob 链接。';
  }
}

function renderConnection(s, tunnel, net, media) {
  var dl = $('kv-connection');
  dl.replaceChildren();
  var effPub = s.effective_public_url || '';
  var effBlob = s.effective_blob_url || '';
  var modeLabel = net.public_mode === 'custom' ? 'custom（自定义通道）' : (net.public_mode === 'local' ? 'local（仅本机）' : 'tailscale-funnel');
  var rows = [
    ['本机监听', 'http://' + (s.listen_addr || '127.0.0.1:8787')],
    ['接入模式', modeLabel],
    ['MCP 公网入口', effPub || '未启用（使用本机地址）'],
    ['媒体 /blob 通道', effBlob ? (effBlob + '/blob/<token>' + (media.blob_public_url ? '（独立通道）' : '（复用 MCP 入口）')) : '未启用公网下载']
  ];
  rows.forEach(function (r) {
    dl.appendChild(el('dt', r[0]));
    var dd = el('dd');
    dd.appendChild(el('code', r[1]));
    dl.appendChild(dd);
  });
  var rawWrap = $('tunnel-raw-wrap');
  if (tunnel && tunnel.detail) {
    rawWrap.style.display = '';
    $('tunnel-raw').textContent = tunnel.detail;
  } else {
    rawWrap.style.display = 'none';
  }
}

function renderAgents(list) {
  var host = $('agent-list');
  host.replaceChildren();
  if (!list.length) {
    var empty = el('div', '尚未配置任何 Agent，点击右上角「+ 新建配置」添加。', 'muted');
    empty.style.padding = '28px';
    empty.style.textAlign = 'center';
    host.appendChild(empty);
    return;
  }
  list.forEach(function (p) {
    var row = el('div', null, 'agent-row' + (p.enabled ? '' : ' disabled'));

    // Col 1: Icon + Name + Status
    var info = el('div', null, 'agent-info');
    info.appendChild(el('div', badgeShort(p.backend), 'agent-badge ' + badgeClass(p.backend)));
    var meta = el('div', null, 'agent-meta');
    var titleLine = el('div', null, 'agent-title-line');
    titleLine.appendChild(el('span', p.name, 'agent-name'));
    titleLine.appendChild(el('span', p.backend, 'agent-backend'));
    if (p.reasoning_effort) {
      titleLine.appendChild(el('span', 'effort:' + p.reasoning_effort, 'agent-backend'));
    }
    meta.appendChild(titleLine);

    var sub = el('div', null, 'agent-sub');
    sub.appendChild(el('span', '', 'mini-dot' + (p.available ? '' : ' missing')));
    var statusText = p.available ? '已就绪' : '未在 PATH 找到命令';
    if (p.description) { statusText += ' · ' + p.description; }
    sub.appendChild(el('span', statusText));
    sub.title = statusText;
    meta.appendChild(sub);
    info.appendChild(meta);
    row.appendChild(info);

    // Col 2: Edit button
    var editBtn = el('button', '详情 ›', 'btn btn-ghost btn-sm');
    editBtn.onclick = function () { openProfileModal(p); };
    row.appendChild(editBtn);

    // Col 3: Model selector button (Magpie style)
    var mBtn = el('button', null, 'model-btn');
    mBtn.title = '默认模型：' + (p.model || '未设置') + '（点击切换）';
    mBtn.appendChild(el('span', p.model || '选择默认模型…', 'model-btn-text'));
    mBtn.appendChild(el('span', '▾', 'model-btn-caret'));
    mBtn.onclick = function (ev) {
      ev.stopPropagation();
      openModelPopover(p, mBtn);
    };
    row.appendChild(mBtn);

    // Col 4: Enable switch
    var sw = el('label', null, 'switch');
    var cb = document.createElement('input');
    cb.type = 'checkbox';
    cb.checked = !!p.enabled;
    cb.onchange = function () {
      saveProfile({ name: p.name, enabled: cb.checked }, function () {});
    };
    sw.appendChild(cb);
    sw.appendChild(el('span', '', 'track'));
    row.appendChild(sw);

    host.appendChild(row);
  });
}

function openModelPopover(profile, anchorEl) {
  popoverProfile = profile;
  var pop = $('model-popover');
  var rect = anchorEl.getBoundingClientRect();
  var top = Math.min(window.innerHeight - 410, rect.bottom + 6);
  if (top < 12) { top = 12; }
  var left = Math.min(window.innerWidth - 392, Math.max(12, rect.right - 380));
  pop.style.top = top + 'px';
  pop.style.left = left + 'px';
  pop.classList.add('open');
  $('popover-search').value = '';
  $('popover-custom').value = profile.model || '';
  renderPopoverList('');
  $('popover-search').focus();
  if (!magpieCatalog.models || !magpieCatalog.models.length) {
    loadMagpieModels(false);
  }
}

function closeModelPopover() {
  $('model-popover').classList.remove('open');
  popoverProfile = null;
}

function renderPopoverList(query) {
  var listEl = $('popover-list');
  listEl.replaceChildren();
  var models = magpieCatalog.models || [];
  if (!models.length) {
    var msg = el('div', magpieCatalog.connected ? '无匹配模型' : '未能从 Magpie 拉取模型列表，可在下方直接输入模型 ID。', 'muted');
    msg.style.padding = '14px';
    listEl.appendChild(msg);
    return;
  }
  var q = (query || '').trim().toLowerCase();
  var groups = [];
  var others = [];
  models.forEach(function (m) {
    if (q) {
      var hay = ((m.id || '') + ' ' + (m.display_name || '') + ' ' + (m.label || '') + ' ' + (m.owned_by || '')).toLowerCase();
      if (hay.indexOf(q) === -1) { return; }
    }
    if (m.routing_group) { groups.push(m); } else { others.push(m); }
  });
  var curModel = popoverProfile ? popoverProfile.model : '';
  function appendSection(title, items) {
    if (!items.length) { return; }
    listEl.appendChild(el('div', title + ' (' + items.length + ')', 'popover-group'));
    items.slice(0, 80).forEach(function (m) {
      var btn = el('button', null, 'popover-item' + (m.id === curModel ? ' selected' : ''));
      var top = el('div', null, 'popover-item-top');
      top.appendChild(el('span', m.display_name || m.id, 'popover-item-name'));
      var ctx = fmtCtx(m.context_length);
      if (ctx) { top.appendChild(el('span', ctx, 'popover-item-ctx')); }
      btn.appendChild(top);
      btn.appendChild(el('div', m.id, 'popover-item-id'));
      btn.onclick = function () {
        if (!popoverProfile) { return; }
        var target = popoverProfile.name;
        closeModelPopover();
        saveProfile({ name: target, model: m.id }, function () {});
      };
      listEl.appendChild(btn);
    });
  }
  appendSection('路由组 Routing Groups', groups);
  appendSection('全部模型', others);
  if (!groups.length && !others.length) {
    var none = el('div', '没有匹配「' + query + '」的模型', 'muted');
    none.style.padding = '14px';
    listEl.appendChild(none);
  }
}

function openProfileModal(p) {
  editingProfileName = p ? p.name : null;
  $('pm-title').textContent = p ? ('编辑配置：' + p.name) : '新建 Agent 配置';
  $('pm-name').value = p ? p.name : '';
  $('pm-name').disabled = !!p;
  $('pm-backend').value = p ? p.backend : 'omp';
  $('pm-model').value = p ? p.model : '';
  if ($('pm-effort')) { $('pm-effort').value = p && p.reasoning_effort ? p.reasoning_effort : ''; }
  $('pm-command').value = p ? (p.command || []).join('\n') : 'omp\n-p\n--mode\ntext\n--provider\nmagpie\n--model\n{model}\n{prompt}';
  $('pm-tags').value = p ? (p.tags || []).join(', ') : 'coding';
  $('pm-desc').value = p ? (p.description || '') : '';
  $('pm-delete').style.display = p ? '' : 'none';
  toast('pm-err', '', true);
  $('profile-modal-bg').classList.add('open');
}

function closeProfileModal() {
  $('profile-modal-bg').classList.remove('open');
}

function saveProfile(payload, done) {
  fetch('/ui/api/profiles/save', { method: 'POST', headers: UI_HEADERS, body: JSON.stringify(payload) })
    .then(function (r) { return r.json(); })
    .then(function (res) {
      if (res.ok) {
        toast('profiles-msg', '已保存到 profiles.json', true);
        if (res.state) { render(res.state); }
        if (done) { done(true); }
      } else {
        toast('profiles-msg', res.error || '保存失败', false);
        toast('pm-err', res.error || '保存失败', false);
        if (done) { done(false); }
      }
    })
    .catch(function (e) {
      toast('profiles-msg', '保存失败：' + e, false);
      if (done) { done(false); }
    });
}

function deleteProfile(name) {
  if (!confirm('确认删除配置「' + name + '」？')) { return; }
  fetch('/ui/api/profiles/delete', { method: 'POST', headers: UI_HEADERS, body: JSON.stringify({ name: name }) })
    .then(function (r) { return r.json(); })
    .then(function (res) {
      if (res.ok) {
        closeProfileModal();
        toast('profiles-msg', '已删除 ' + name, true);
        if (res.state) { render(res.state); }
      } else {
        toast('pm-err', res.error || '删除失败', false);
      }
    });
}

function loadMagpieModels(forceRefresh) {
  var url = '/ui/api/magpie/models' + (forceRefresh ? '?refresh=1' : '');
  fetch(url)
    .then(function (r) { return r.json(); })
    .then(function (cat) {
      magpieCatalog = cat || { connected: false, total: 0, models: [] };
      if ($('model-popover').classList.contains('open')) {
        renderPopoverList($('popover-search').value);
      }
      if (forceRefresh) {
        toast('profiles-msg', magpieCatalog.connected ? ('已刷新：' + magpieCatalog.total + ' 个模型') : ('Magpie 未连接：' + (magpieCatalog.error || '')), magpieCatalog.connected);
        refresh();
      }
    })
    .catch(function () {});
}

function renderWorkspaces(list) {
  var body = $('workspaces').querySelector('tbody');
  body.replaceChildren();
  if (!list.length) {
    var tr = el('tr');
    var td = el('td', '暂无工作区', 'muted');
    td.colSpan = 3;
    tr.appendChild(td);
    body.appendChild(tr);
    return;
  }
  list.forEach(function (w) {
    var tr = el('tr');
    tr.appendChild(el('td', w.name, 't-name'));
    var ptd = el('td');
    ptd.appendChild(el('code', w.path));
    tr.appendChild(ptd);
    var act = el('td', null, 'col-actions');
    var rm = el('button', '移除', 'btn btn-danger btn-sm');
    rm.onclick = function () { wsAction('remove', { name: w.name }); };
    act.appendChild(rm);
    tr.appendChild(act);
    body.appendChild(tr);
  });
}

function pickWorkspaceFolder() {
  var btn = $('btn-ws-pick');
  btn.disabled = true;
  btn.textContent = '等待选择…';
  toast('ws-msg', '', true);
  fetch('/ui/api/pick-folder', {
    method: 'POST',
    headers: UI_HEADERS,
    body: JSON.stringify({ initial_dir: $('ws-path').value.trim() })
  })
    .then(function (r) { return r.json(); })
    .then(function (res) {
      if (res.ok && res.path) {
        $('ws-path').value = res.path;
        if (!$('ws-name').value.trim()) {
          var parts = res.path.replace(/[\\/]+$/, '').split(/[\\/]/);
          var base = parts[parts.length - 1];
          if (base) { $('ws-name').value = base; }
        }
        toast('ws-msg', '已选择：' + res.path, true);
      } else if (res.error) {
        toast('ws-msg', res.error, false);
      }
    })
    .catch(function (e) { toast('ws-msg', '打开选择器失败：' + e, false); })
    .finally(function () {
      btn.disabled = false;
      btn.textContent = '选择文件夹…';
    });
}

function wsAction(action, body) {
  toast('ws-msg', '', true);
  fetch('/ui/api/workspaces/' + action, { method: 'POST', headers: UI_HEADERS, body: JSON.stringify(body) })
    .then(function (r) { return r.json(); })
    .then(function (res) {
      if (res.ok) {
        if (action === 'add') { $('ws-name').value = ''; $('ws-path').value = ''; }
        toast('ws-msg', action === 'add' ? '已添加工作区' : '已移除工作区', true);
        if (res.state) { render(res.state); }
      } else {
        toast('ws-msg', res.error || '操作失败', false);
      }
    });
}

function renderPromptPresets(presets) {
  var host = $('prompt-presets');
  host.replaceChildren();
  presets.forEach(function (p) {
    var lbl = el('label', null, 'switch');
    var cb = document.createElement('input');
    cb.type = 'checkbox';
    cb.checked = !!p.enabled;
    cb.onchange = function () {
      var map = {};
      map[p.id] = cb.checked;
      postSettings({ prompt_presets: map }, 'prompt-msg', '已更新，下次会话生效');
    };
    lbl.appendChild(cb);
    lbl.appendChild(el('span', '', 'track'));
    var txt = el('span', null, 'switch-text');
    txt.appendChild(el('span', p.title, 'switch-title'));
    txt.appendChild(el('span', p.description, 'switch-desc'));
    lbl.appendChild(txt);
    host.appendChild(lbl);
  });
}

function postSettings(body, toastId, okMsg) {
  fetch('/ui/api/settings', { method: 'POST', headers: UI_HEADERS, body: JSON.stringify(body) })
    .then(function (r) { return r.json(); })
    .then(function (res) {
      if (res.ok) {
        if (toastId) { toast(toastId, okMsg || '已保存', true); }
        if (res.state) { render(res.state); }
      } else if (toastId) {
        toast(toastId, res.error || '保存失败', false);
      }
    });
}

function renderTools(list) {
  var writable = list.filter(function (t) { return t.destructive; });
  var readonly = list.filter(function (t) { return !t.destructive; });
  $('tools-summary').textContent = writable.length + ' 个可配置确认卡 · ' + readonly.length + ' 个只读';

  var wb = $('tools-writable').querySelector('tbody');
  wb.replaceChildren();
  writable.forEach(function (t) {
    var tr = el('tr');
    tr.appendChild(el('td', t.name, 't-name'));
    var htd = el('td'); htd.appendChild(pillHints(t)); tr.appendChild(htd);
    var ctd = el('td');
    var sw = el('label', null, 'switch');
    var cb = document.createElement('input');
    cb.type = 'checkbox';
    cb.checked = !!t.card;
    cb.onchange = function () {
      var cards = [];
      writable.forEach(function (x) {
        var on = (x.name === t.name) ? cb.checked : x.card;
        if (on) { cards.push(x.name); }
      });
      postSettings({ approval_cards: cards });
    };
    sw.appendChild(cb); sw.appendChild(el('span', '', 'track'));
    ctd.appendChild(sw);
    tr.appendChild(ctd);
    tr.appendChild(el('td', t.description, 't-purpose'));
    wb.appendChild(tr);
  });

  var rb = $('tools-readonly').querySelector('tbody');
  rb.replaceChildren();
  readonly.forEach(function (t) {
    var tr = el('tr');
    tr.appendChild(el('td', t.name, 't-name'));
    var htd = el('td'); htd.appendChild(pillHints(t)); tr.appendChild(htd);
    tr.appendChild(el('td', t.description, 't-purpose'));
    rb.appendChild(tr);
  });
}

function renderJobs(list) {
  var body = $('jobs').querySelector('tbody');
  body.replaceChildren();
  if (!list.length) {
    var tr = el('tr');
    var td = el('td', '暂无后台任务', 'muted');
    td.colSpan = 6;
    tr.appendChild(td);
    body.appendChild(tr);
    return;
  }
  list.forEach(function (j) {
    var tr = el('tr');
    tr.appendChild(el('td', j.id, 't-name'));
    tr.appendChild(el('td', j.status));
    tr.appendChild(el('td', j.exit_code === undefined || j.exit_code === null ? '—' : String(j.exit_code)));
    tr.appendChild(el('td', j.started_at));
    var ctd = el('td'); ctd.appendChild(el('code', j.command)); tr.appendChild(ctd);
    var act = el('td', null, 'col-actions');
    if (j.status === 'running') {
      var btn = el('button', '停止', 'btn btn-danger btn-sm');
      btn.onclick = function () {
        fetch('/ui/api/jobs/cancel', { method: 'POST', headers: UI_HEADERS, body: JSON.stringify({ id: j.id }) })
          .then(function () { refresh(); });
      };
      act.appendChild(btn);
    }
    tr.appendChild(act);
    body.appendChild(tr);
  });
}

function refresh() {
  fetch('/ui/api/state')
    .then(function (r) { return r.json(); })
    .then(render)
    .catch(function () { $('dot').className = 'dot down'; $('sidebar-status').textContent = '连接中断'; });
}

function copyEndpoint() {
  var url = (lastState && lastState.oauth_endpoint) || ($('oauth-endpoint') && $('oauth-endpoint').textContent) || '';
  if (!url || url === '—') { return; }
  if (navigator.clipboard && navigator.clipboard.writeText) {
    navigator.clipboard.writeText(url).then(function () {
      var b = $('btn-copy');
      b.textContent = '已复制';
      setTimeout(function () { b.textContent = '复制 MCP 地址'; }, 1500);
    });
  } else {
    prompt('MCP URL:', url);
  }
}

function copyLegacyEndpoint() {
  fetch('/ui/api/endpoint')
    .then(function (r) { return r.json(); })
    .then(function (ep) {
      var url = ep.public || ep.local || '';
      if (!url) { return; }
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(url).then(function () {
          var b = $('btn-copy-legacy-endpoint');
          if (b) {
            b.textContent = '已复制';
            setTimeout(function () { b.textContent = '复制密钥地址'; }, 1500);
          }
        });
      } else {
        prompt('Legacy MCP URL:', url);
      }
    })
    .catch(function () {});
}

function rotateKey() {
  if (!confirm('确认重置密钥？重置后使用旧 URL 密钥接入的客户端会立即断连，需要重新粘贴新的密钥地址（OAuth 客户端不受影响）。')) { return; }
  fetch('/ui/api/key/rotate', { method: 'POST', headers: UI_HEADERS })
    .then(function (r) { return r.json(); })
    .then(function (res) { if (res.state) { render(res.state); } });
}

function fmtRemain(sec) {
  if (sec <= 0) { return '已过期'; }
  var m = Math.floor(sec / 60);
  var s = sec % 60;
  return (m > 0 ? m + ' 分 ' : '') + s + ' 秒';
}

function renderOAuthPairing(p) {
  var codeEl = $('oauth-pairing-code');
  var cdEl = $('oauth-pairing-countdown');
  var hintEl = $('oauth-pairing-hint');
  if (!codeEl || !p) { return; }
  if (p.locked) {
    codeEl.textContent = '—';
    cdEl.textContent = '已锁定';
    cdEl.className = 'badge badge-off';
    hintEl.textContent = '连续输错次数过多，配对码已锁定；点击「重新生成配对码」解除并轮换。';
    return;
  }
  codeEl.textContent = p.code || '—';
  cdEl.textContent = fmtRemain(p.expires_in_sec || 0);
  cdEl.className = 'badge ' + ((p.expires_in_sec || 0) > 0 ? 'badge-on' : 'badge-off');
  if (p.remaining_tries !== undefined && p.remaining_tries < 6) {
    hintEl.textContent = '剩余尝试次数：' + p.remaining_tries + '（输错过多会自动锁定）。';
  } else {
    hintEl.textContent = '在授权页输入此码即可批准客户端；提交后立即失效并自动轮换。';
  }
}

function fmtUnix(sec) {
  if (!sec) { return '—'; }
  var d = new Date(sec * 1000);
  try { return d.toLocaleString(); } catch (e) { return String(sec); }
}

function renderOAuthGrants(list) {
  var body = $('oauth-grants').querySelector('tbody');
  body.replaceChildren();
  if (!list || !list.length) {
    var tr = el('tr');
    var td = el('td', '暂无已授权的 OAuth 客户端', 'muted');
    td.colSpan = 6;
    tr.appendChild(td);
    body.appendChild(tr);
    return;
  }
  var ttlOptions = [
    { v: 0, label: '无限' },
    { v: 30, label: '30 天' },
    { v: 7, label: '7 天' },
    { v: 1, label: '1 天' }
  ];
  list.forEach(function (g) {
    var tr = el('tr');
    tr.appendChild(el('td', (g.client_name || g.client_id || '—'), 't-name'));
    tr.appendChild(el('td', fmtUnix(g.created_at)));
    tr.appendChild(el('td', fmtUnix(g.last_used_at)));
    var ttlTd = el('td');
    var sel = document.createElement('select');
    sel.style.cssText = 'padding:3px 6px;border-radius:6px;border:1px solid var(--line);background:var(--card);color:var(--ink);font-size:12px';
    ttlOptions.forEach(function (opt) {
      var o = document.createElement('option');
      o.value = String(opt.v);
      o.textContent = opt.label;
      sel.appendChild(o);
    });
    var curTTL = typeof g.refresh_ttl_days === 'number' ? g.refresh_ttl_days : 0;
    sel.value = String(curTTL);
    sel.onchange = function () {
      var nextTTL = parseInt(sel.value, 10);
      sel.disabled = true;
      fetch('/ui/api/oauth/grant-ttl', { method: 'POST', headers: UI_HEADERS, body: JSON.stringify({ id: g.id, ttl_days: nextTTL }) })
        .then(function (r) { return r.json(); })
        .then(function (res) {
          if (res.ok) {
            toast('oauth-pairing-msg', '已更新授权有效期', true);
            renderOAuthGrants(res.grants || []);
          } else {
            toast('oauth-pairing-msg', res.error || '更新失败', false);
            sel.value = String(curTTL);
          }
        })
        .catch(function () {
          toast('oauth-pairing-msg', '请求失败', false);
          sel.value = String(curTTL);
        })
        .finally(function () { sel.disabled = false; });
    };
    ttlTd.appendChild(sel);
    tr.appendChild(ttlTd);
    tr.appendChild(el('td', g.refresh_expires_at ? fmtUnix(g.refresh_expires_at) : '无限'));
    var act = el('td', null, 'col-actions');
    var btn = el('button', '撤销', 'btn btn-danger btn-sm');
    btn.onclick = function () {
      if (!confirm('确认撤销该 OAuth 客户端的授权？')) { return; }
      fetch('/ui/api/oauth/revoke', { method: 'POST', headers: UI_HEADERS, body: JSON.stringify({ id: g.id }) })
        .then(function (r) { return r.json(); })
        .then(function (res) {
          if (res.ok) { renderOAuthGrants(res.grants || []); loadOAuthPairing(); }
        });
    };
    act.appendChild(btn);
    tr.appendChild(act);
    body.appendChild(tr);
  });
}

function loadOAuthPairing() {
  fetch('/ui/api/oauth/pairing')
    .then(function (r) { return r.json(); })
    .then(renderOAuthPairing)
    .catch(function () {});
}

function loadOAuthGrants() {
  fetch('/ui/api/oauth/grants')
    .then(function (r) { return r.json(); })
    .then(function (res) { if (res && res.ok) { renderOAuthGrants(res.grants || []); } })
    .catch(function () {});
}

function loadOAuth() {
  loadOAuthPairing();
  loadOAuthGrants();
  fetch('/ui/api/state')
    .then(function (r) { return r.json(); })
    .then(function (s) {
      if (s.oauth_endpoint) { $('oauth-endpoint').textContent = s.oauth_endpoint; }
    })
    .catch(function () {});
}

function regenerateOAuthPairing() {
  fetch('/ui/api/oauth/pairing', { method: 'POST', headers: UI_HEADERS })
    .then(function (r) { return r.json(); })
    .then(function (p) { if (p && p.ok) { renderOAuthPairing(p); } })
    .catch(function () {});
}

function copyOAuthEndpoint() {
  var url = $('oauth-endpoint').textContent || '';
  if (!url || url === '—') { return; }
  if (navigator.clipboard && navigator.clipboard.writeText) {
    navigator.clipboard.writeText(url).then(function () {
      var b = $('btn-oauth-copy-endpoint');
      b.textContent = '已复制';
      setTimeout(function () { b.textContent = '复制 OAuth MCP 地址'; }, 1500);
    });
  } else {
    prompt('OAuth MCP endpoint:', url);
  }
}

// ---- Wire events ----
document.querySelectorAll('.nav-item').forEach(function (b) {
  b.onclick = function () { switchView(b.getAttribute('data-view')); };
});
$('funnel-toggle').onchange = function () {
  var enable = $('funnel-toggle').checked;
  $('funnel-toggle').disabled = true;
  fetch('/ui/api/tunnel/' + (enable ? 'enable' : 'disable'), { method: 'POST', headers: UI_HEADERS })
    .then(function (r) { return r.json(); })
    .then(function (res) { if (res.state) { render(res.state); } })
    .finally(function () { $('funnel-toggle').disabled = false; });
};
$('btn-copy').onclick = copyEndpoint;
if ($('btn-copy-legacy-endpoint')) { $('btn-copy-legacy-endpoint').onclick = copyLegacyEndpoint; }
$('btn-rotate').onclick = rotateKey;
$('btn-oauth-regenerate').onclick = regenerateOAuthPairing;
$('btn-oauth-copy-endpoint').onclick = copyOAuthEndpoint;
if ($('opt-require-pairing-window')) {
  $('opt-require-pairing-window').onchange = function () {
    postSettings({ require_pairing_window: $('opt-require-pairing-window').checked }, 'oauth-pairing-msg', '已更新并立即生效');
  };
}
if ($('oauth-default-grant-ttl')) {
  $('oauth-default-grant-ttl').onchange = function () {
    postSettings({ oauth_default_grant_ttl_days: parseInt($('oauth-default-grant-ttl').value, 10) }, 'oauth-pairing-msg', '已更新并立即生效');
  };
}
if ($('btn-oauth-window-open')) {
  $('btn-oauth-window-open').onclick = function () {
    fetch('/ui/api/oauth/pairing-window', { method: 'POST', headers: UI_HEADERS, body: JSON.stringify({ open: true, minutes: 5 }) })
      .then(function (r) { return r.json(); })
      .then(function (res) {
        if (res.ok) {
          toast('oauth-pairing-msg', '已开放公网配对 5 分钟', true);
          if (res.state) { render(res.state); }
          loadOAuthPairing();
        } else {
          toast('oauth-pairing-msg', res.error || '操作失败', false);
        }
      })
      .catch(function () { toast('oauth-pairing-msg', '请求失败', false); });
  };
}
if ($('btn-oauth-window-close')) {
  $('btn-oauth-window-close').onclick = function () {
    fetch('/ui/api/oauth/pairing-window', { method: 'POST', headers: UI_HEADERS, body: JSON.stringify({ open: false }) })
      .then(function (r) { return r.json(); })
      .then(function (res) {
        if (res.ok) {
          toast('oauth-pairing-msg', '已锁定公网配对', true);
          if (res.state) { render(res.state); }
        } else {
          toast('oauth-pairing-msg', res.error || '操作失败', false);
        }
      })
      .catch(function () { toast('oauth-pairing-msg', '请求失败', false); });
  };
}
if ($('opt-allow-legacy-key')) {
  $('opt-allow-legacy-key').onchange = function () {
    postSettings({ allow_legacy_url_key: $('opt-allow-legacy-key').checked }, 'legacy-key-msg', '已更新并立即生效');
  };
}
if ($('opt-autostart')) {
  $('opt-autostart').onchange = function () {
    var el = $('opt-autostart');
    var want = el.checked;
    el.disabled = true;
    fetch('/ui/api/autostart', { method: 'POST', headers: UI_HEADERS, body: JSON.stringify({ enabled: want }) })
      .then(function (r) { return r.json(); })
      .then(function (res) {
        if (res.ok) {
          toast('autostart-msg', want ? '已开启开机自启动' : '已关闭开机自启动', true);
        } else {
          toast('autostart-msg', res.error || '设置失败', false);
        }
        if (res.state) { render(res.state); }
      })
      .catch(function () { el.checked = !want; toast('autostart-msg', '请求失败', false); })
      .finally(function () { el.disabled = false; });
  };
}
$('btn-theme').onclick = cycleTheme;
$('btn-magpie-refresh').onclick = function () { loadMagpieModels(true); };
$('btn-profile-new').onclick = function () { openProfileModal(null); };
$('pm-close').onclick = closeProfileModal;
$('pm-cancel').onclick = closeProfileModal;
$('pm-delete').onclick = function () { if (editingProfileName) { deleteProfile(editingProfileName); } };
$('pm-save').onclick = function () {
  var cmd = $('pm-command').value.split(/\r?\n/).map(function (x) { return x.trim(); }).filter(Boolean);
  var tags = $('pm-tags').value.split(',').map(function (x) { return x.trim(); }).filter(Boolean);
  saveProfile({
    name: $('pm-name').value.trim(),
    backend: $('pm-backend').value.trim(),
    model: $('pm-model').value.trim(),
    reasoning_effort: $('pm-effort') ? $('pm-effort').value : '',
    command: cmd,
    tags: tags,
    description: $('pm-desc').value.trim()
  }, function (ok) { if (ok) { closeProfileModal(); } });
};
$('popover-search').oninput = function () { renderPopoverList($('popover-search').value); };
$('popover-custom-apply').onclick = function () {
  var v = $('popover-custom').value.trim();
  if (!v || !popoverProfile) { return; }
  var target = popoverProfile.name;
  closeModelPopover();
  saveProfile({ name: target, model: v }, function () {});
};
document.addEventListener('click', function (ev) {
  var pop = $('model-popover');
  if (pop.classList.contains('open') && !pop.contains(ev.target)) {
    closeModelPopover();
  }
});
$('btn-ws-pick').onclick = pickWorkspaceFolder;
$('btn-ws-add').onclick = function () {
  wsAction('add', { name: $('ws-name').value.trim(), path: $('ws-path').value.trim() });
};
if ($('opt-allow-external')) {
  $('opt-allow-external').onchange = function () {
    postSettings({ allow_external_paths: $('opt-allow-external').checked }, 'ws-policy-msg', '已更新并立即生效');
  };
}
if ($('opt-allow-agent-add-ws')) {
  $('opt-allow-agent-add-ws').onchange = function () {
    postSettings({ allow_agent_add_workspace: $('opt-allow-agent-add-ws').checked }, 'ws-policy-msg', '已更新并立即生效');
  };
}
$('opt-redact').onchange = function () {
  postSettings({ redact_output: $('opt-redact').checked });
};
$('opt-custom-prompt').oninput = function () { window._customPromptDirty = true; };
$('btn-save-prompt').onclick = function () {
  window._customPromptDirty = false;
  postSettings({ custom_prompt: $('opt-custom-prompt').value }, 'prompt-msg', '已保存，下次会话生效');
};
$('btn-clear-prompt').onclick = function () {
  window._customPromptDirty = false;
  $('opt-custom-prompt').value = '';
  postSettings({ custom_prompt: '' }, 'prompt-msg', '已清空');
};
$('net-mode').onchange = function () {
  window._netDirty = true;
  syncNetModeUI();
};
$('net-custom-url').oninput = function () { window._netDirty = true; };
$('btn-save-network').onclick = function () {
  window._netDirty = false;
  postSettings({
    network: {
      public_mode: $('net-mode').value,
      custom_public_url: $('net-custom-url').value.trim()
    }
  }, 'net-msg', '网络配置已保存并立即生效');
};
['media-blob-url', 'media-ttl', 'media-uses', 'media-inline'].forEach(function (id) {
  $(id).oninput = function () { window._mediaDirty = true; };
});
$('btn-save-media').onclick = function () {
  window._mediaDirty = false;
  postSettings({
    media: {
      blob_public_url: $('media-blob-url').value.trim(),
      blob_ttl_sec: parseInt($('media-ttl').value, 10) || 60,
      blob_max_uses: parseInt($('media-uses').value, 10) || 1,
      inline_image_kib: Math.max(0, parseInt($('media-inline').value, 10) || 0)
    }
  }, 'media-msg', '媒体通道配置已保存并立即生效');
};
['int-everything-url', 'int-magpie-url'].forEach(function (id) {
  if ($(id)) { $(id).oninput = function () { window._intDirty = true; }; }
});
if ($('btn-save-integrations')) {
  $('btn-save-integrations').onclick = function () {
    window._intDirty = false;
    fetch('/ui/api/settings', {
      method: 'POST',
      headers: UI_HEADERS,
      body: JSON.stringify({
        integrations: {
          everything_url: $('int-everything-url').value.trim(),
          magpie_url: $('int-magpie-url').value.trim()
        }
      })
    })
      .then(function (r) { return r.json(); })
      .then(function (res) {
        if (res.ok) {
          toast('int-msg', '集成配置已保存并立即生效', true);
          if (res.state) { render(res.state); }
          loadMagpieModels(true);
        } else {
          toast('int-msg', res.error || '保存失败', false);
        }
      })
      .catch(function () { toast('int-msg', '请求失败', false); });
  };
}
$('btn-cancel-all').onclick = function () {
  fetch('/ui/api/jobs/cancel-all', { method: 'POST', headers: UI_HEADERS })
    .then(function (r) { return r.json(); })
    .then(function (res) { toast('jobs-msg', res.message || '已停止', true); refresh(); });
};

applyTheme(currentTheme());
try {
  var savedView = localStorage.getItem('ui-view');
  if (savedView && VIEW_META[savedView]) { switchView(savedView); }
} catch (e) {}
refresh();
loadMagpieModels(false);
loadOAuth();
var _refreshInFlight = false;
var _pairingInFlight = false;
function pollRefresh() {
  if (document.hidden || _refreshInFlight) return;
  _refreshInFlight = true;
  fetch('/ui/api/state')
    .then(function (r) { return r.json(); })
    .then(render)
    .catch(function () { $('dot').className = 'dot down'; $('sidebar-status').textContent = '连接中断'; })
    .finally(function () { _refreshInFlight = false; });
}
function pollOAuthPairing() {
  if (document.hidden || _pairingInFlight) return;
  _pairingInFlight = true;
  fetch('/ui/api/oauth/pairing')
    .then(function (r) { return r.json(); })
    .then(renderOAuthPairing)
    .catch(function () {})
    .finally(function () { _pairingInFlight = false; });
}
document.addEventListener('visibilitychange', function () {
  if (!document.hidden) {
    pollRefresh();
    pollOAuthPairing();
  }
});
setInterval(pollRefresh, 5000);
setInterval(pollOAuthPairing, 5000);
</script>
</body>
</html>`

var uiTemplate = template.Must(template.New("ui").Parse(uiPageHTML))
