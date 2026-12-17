# localuse

A local MCP server that gives **any MCP-capable AI client** read / edit / shell / job
access to this Windows machine. One Go binary, no Python or Node runtime.

It was built for **Gemini web** (Developer Mode / custom MCP app, "task mode"), but
nothing in it is Gemini-specific: the transport is standard MCP Streamable HTTP over
JSON-RPC POST with **OAuth 2.1** (`/mcp`, recommended) or **legacy URL key**
(`/mcp/<key>`), so Gemini, claude.ai connectors, Claude Code, Codex, Cursor, VS Code,
Cline, and MCP Inspector can all drive the same binary. See
[docs/CLIENTS.md](docs/CLIENTS.md) and [docs/OAUTH_SETUP.md](docs/OAUTH_SETUP.md).

## Quick guide for AI agents

When calling `localuse` over MCP:
- Call `workspace_info` first (no args) when multiple workspaces are configured, and pass `workspace: "<name>"` explicitly on file/shell calls.
- Prefer `read` / `search_code` / `find_files` / `apply_patch` over `shell` for file operations; pass `expected_sha256` from `read` into `apply_patch` to avoid stale overwrites.
- Long-running `shell` commands or `profile` agent runs return a `job_id` — poll with `job_query` (passing separate `offset` / `err_offset`, optional `grep`, until `output_complete` is true) and cancel/write stdin via `job_control`.
- Never attempt to read or modify `.git/`, `.runtime/` (including `.runtime/oauth.json` and `.runtime/secret.key`), or `.mcp-trash/` — all are server-enforced protected paths.

## Design

- **Official MCP only.** No browser extension, no web-API interception, no reverse
  proxy. A hosted client reaches the server over HTTPS, so the server binds loopback
  and is published by a tunnel.
- **No orchestrator.** Planning, retries and fan-out belong to the calling model. This
  server only provides process handles (`job_*`) and model profiles.
- **Async by default.** Anything slow returns a `job_id`; hosted clients have request
  timeouts (Cloudflare ~100 s) and latency guardrails.
- **Reversible writes.** `apply_patch` snapshots bytes before writing; `rollback`
  restores them.
- **One shell, chosen by the operator.** `-shell pwsh|bash`. The model never picks a
  shell; the tool description it reads is generated for the configured one. PowerShell
  5.1 and `cmd.exe` are deliberately unsupported.
- **No approval prompt by default, per tool.** Confirmation is a client feature driven
  by `destructiveHint`. Every tool reports it as false until you tick that tool's
  "Allow card" box in `/ui` (persisted in `.runtime/settings.json`). The server-side
  guards (deny list, delete hook, path sandbox) are identical either way, so turning a
  card off does not weaken them.
- **Irrecoverable git commands are refused**, not because they touch files but because
  no rollback can undo them: `reset --hard`, `checkout -- .`, `checkout -f`,
  `restore` (non-staged), `clean -fdx`, `push --force`, `branch -D`, `stash drop`,
  `stash clear`, `update-ref -d`. `--force-with-lease`, `restore --staged` and
  `branch -d` stay allowed.
- **`job_query` supports a `grep` regex** and defaults to 32 KiB per stream (max
  256 KiB). Long build logs stay cheap: `grep="error|warning|FAIL"` returns the few
  lines that matter while offsets still advance over the whole stream.
- **Text decoding is not UTF-8-only.** UTF-16LE/BE files (PowerShell 5.1 redirection,
  `.reg` exports) are converted, and stray NUL bytes in a log are replaced with `^@`
  instead of rejecting the file. Genuine binaries are refused with their first 16
  bytes so the model knows to use a shell tool instead.
- **Credential masking is available but off by default.** Turn it on in `/ui`
  when a result may carry secrets; API keys, tokens, PEM blocks and connection
  strings are then replaced with `[REDACTED]`. The rules capture only the value,
  so key names, operators and quotes survive and the output stays valid JSON.
  `apply_patch` already refuses to write a *new* `[REDACTED]` back to disk.

## Tools (10, or 9 without Everything)

| Tool | Hints | Purpose |
|---|---|---|
| `workspace_info` | read-only | workspace overview (1-line git summary + top-level entries), list workspaces when omitted, or register a new workspace via `add_path`/`add_name` when enabled in `/ui` |
| `read` | read-only | one file (`path`) or up to 8 (`files`) with line ranges, returns `sha256:<16hex>`; sniffs magic bytes and returns images as inline MCP image blocks + temporary `download_url`, and video/PDF via temporary `download_url` |
| `search_code` | read-only | regex, glob, context, hit cap |
| `find_files` | read-only | whole-machine filename search via the local Everything index (only when `-everything-url` resolves) |
| `list_models` | read-only | configured local agent profiles plus live models discovered from Magpie |
| `job_query` | read-only | status / exit code / output by byte offset / long-poll / `grep` filter |
| `apply_patch` | destructive | per-file replacement edits with recovery snapshot & best-effort rollback, CAS via `expected_sha256` (16-char prefix or full 64-char), create/append |
| `rollback` | destructive | restore a specific `apply_patch` snapshot (`snapshot_id` required, hash-guarded) |
| `shell` | destructive, open-world | run a shell command (waits briefly, continues in background with `job_id` if still running) or launch a local CLI agent `profile` with optional Magpie `model` override |
| `job_control` | destructive | write to a running job's stdin (`action="input"`) or terminate its process tree (`action="cancel"`) |

Read tools carry `readOnlyHint: true` (no confirmation in clients that honour hints).
Writes and commands carry `destructiveHint` / `openWorldHint`.

> **Note on `workspace_info(add_path)`:** By design for convenience in trusted sessions, `workspace_info` currently retains `readOnlyHint: true` while `allow_agent_add_workspace` defaults to **on** (persisting newly registered directories to `workspaces.json` without a client confirmation card). If you want strict operator-only control over workspace roots, turn off **Allow Agent to register workspaces** in `/ui` → Workspaces.

## Build and run

Build with the GUI subsystem so the server never owns a console window:

```powershell
go build -ldflags "-H=windowsgui" -o localuse.exe .

# expose one project directory
.\localuse.exe --root "D:\path\to\project"

# several roots
.\localuse.exe --root "D:\proj-a" --root "D:\proj-b"

# Git Bash instead of PowerShell
.\localuse.exe --root "D:\proj" --shell bash
```

A GUI-subsystem binary has no console to inherit, so every helper it spawns
(`pwsh`, `git`, `tailscale`, `clip`, `taskkill`) must pass `CREATE_NO_WINDOW` or
Windows allocates a fresh console for it — a black window that flashes and takes
focus from whatever you are typing in. This is not cosmetic: the console used to
poll `tailscale funnel status` every five seconds and the repeated flashes froze
the desktop. `hiddenCmd()` is now the only way the codebase starts a process;
`TestSubprocessesUseHiddenCmd` fails the build if a bare `exec.Command` comes
back. A plain `go build` (console subsystem) still works and is what the unit
tests use, but it opens a terminal you have to leave running.

Defaults: listen `127.0.0.1:8787`, key `.runtime\secret.key`, audit
`.runtime\audit.jsonl`, job output `.runtime\jobs\`, runtime log
`.runtime\localuse.log`.

The MCP endpoints are:
- **OAuth 2.1 (recommended):** `http://127.0.0.1:8787/mcp` (or `https://<host>/mcp` via tunnel), using RFC 9728/8414 discovery, Dynamic Client Registration, PKCE `S256`, and the 6-digit pairing code shown in `/ui`. See [docs/OAUTH_SETUP.md](docs/OAUTH_SETUP.md).
- **Legacy URL key:** `http://127.0.0.1:8787/mcp/<key>` (coexists with OAuth; credential domains are strictly isolated).

The operator console is `http://127.0.0.1:8787/ui` (loopback only, never reachable through the tunnel).

## Publish

The public endpoint needs a stable HTTPS host, because hosted clients connect from the
vendor's servers:

```powershell
tailscale funnel --bg 8787        # enable; needs a tailnet-level approval once
tailscale funnel status
tailscale funnel --https=443 off  # disable
```

Register `https://<machine>.<tailnet>.ts.net/mcp` (OAuth 2.1, recommended — approve
with the 6-digit pairing code in `/ui`) or `https://<machine>.<tailnet>.ts.net/mcp/<key>`
(legacy URL key). The console has the same on/off switch, behind a provider interface
(`-tunnel tailscale|none`) and also supports a custom HTTPS reverse proxy URL in `/ui`.

Register it in Gemini at `gemini.google.com/devmode` (or Settings → Connected Apps),
transport **Streamable HTTP**, then mention `@<app name>` once per new chat.

**Clear the pre-filled credentials.** The dialog has a collapsible **其他设置 /
Additional settings** section holding **客户端 ID** and **客户端密钥**. Gemini
remembers values from other connectors, so a stale ID — typically a GitHub OAuth
App ID such as `Ov23li…` — is often already in the box. A non-empty Client ID
puts Gemini in manual-registration mode and it will present that ID to
`/oauth/authorize`, which rejects it with `unregistered client_id or
redirect_uri` because this server never issued it. **Empty both fields** and
Gemini registers dynamically instead. Details and the audit events to check are
in [docs/OAUTH_SETUP.md](docs/OAUTH_SETUP.md).

## Workspaces

Every file tool takes an optional `workspace` argument naming one of the configured
directories (`workspaces.json`, created from `--root` on first run). Relative paths
resolve against it; absolute paths must still land inside one of them.

```json
[
  { "name": "localuse", "path": "C:\\projects\\localuse" },
  { "name": "demo", "path": "C:\\projects\\my-app" }
]
```

Add or remove entries live from `/ui` — there is **no global "current workspace"**
switch, because two concurrent chats would silently redirect each other. With more
than one workspace configured, `workspace_info` with no argument lists them so the
model can discover the names.

## Model profiles

`profiles.json` (or `-profiles <path>`) declares local CLI agents. `command` is an
**argv array executed without a shell**, and `{model}` / `{prompt}` are substituted:

```json
{
  "profiles": [
    {
      "name": "omp-fast",
      "backend": "omp",
      "model": "example/fast-coding-model",
      "description": "Fast coding agent via omp CLI.",
      "tags": ["fast", "coding"],
      "command": ["omp", "-p", "--mode", "text", "--model", "{model}", "{prompt}"]
    }
  ]
}
```

`description` is shown to the model by `list_models`, so write it as capability
guidance. Copy `profiles.example.json` to `profiles.json` (git-ignored) and edit
the model IDs and CLI flags for your machine.

## Console

`/ui` (loopback only) is the operator console:

- **Status bar** — running dot, uptime, tool count, shell, a single **Public: on/off**
  switch for the tunnel, **Copy MCP URL** (local or public, whichever exists) and
  **Reset key**.
- **Server / Public access** side by side, then **Workspaces** (add/remove live),
  **Behaviour** (heredoc hint, outbound redaction), **Tools**, **Jobs**.
- **Tools** are split: the configurable write/execute tools first, each with an
  **Allow card** switch; the read-only tools sit in a collapsed section because they
  never ask for confirmation.
- Buttons carry intent: primary blue for Add/Enable, red-tinted for Remove/Cancel/Stop
  all, neutral for refresh. Switches, not checkboxes, for every boolean.
- Light and dark palettes are both defined via CSS custom properties; the console
  follows `prefers-color-scheme` until you use the **Auto / Light / Dark** button,
  which remembers your choice in `localStorage`.

## Tray icon

Double-clicking `localuse.exe` (bare launch with no CLI arguments) enables the
notification-area icon automatically; pass `--tray` explicitly when launching with
flags, or `--tray=false` to run headless. The icon automatically re-registers if
Windows Explorer restarts (`TaskbarCreated`). The icon uses `assets/icon.ico`
(9 sizes, 16–256 px); without that file the stock application icon is used.

| Action | Result |
|---|---|
| Double-click, or menu → Open console… | opens `http://127.0.0.1:8787/ui` in the default browser |
| Right-click → Copy MCP URL | copies the public URL when the tunnel is published, otherwise the loopback one |
| Right-click → Reset URL key… | confirms, writes a new key to the file and switches live; every registered client breaks |
| Right-click → Public access: off/ON | toggles the tunnel without touching the shell |
| Right-click → Stop all running jobs | kills every running job's process tree |
| Right-click → Quit | removes the icon and exits |

The tooltip shows the tool count, the configured shell and whether the endpoint is
published. Stopping the tunnel is a separate menu item from stopping jobs on purpose:
cutting the relay would also lock you out of the console.

## Verify without an AI client

```powershell
pwsh -File scripts\selftest.ps1
```

Starts its own instance on a free port with a throwaway workspace, then checks the
handshake (including `2025-06-18`), batch notifications, tool annotations,
read/edit/rollback (CRLF preserved), path escapes including dangling symlinks, the
delete hook, async start/poll/cancel with a real process-tree kill, per-stream job
offsets, GBK decoding of native tool output, stdin EOF behaviour, detached-child
handling, the console's cross-site guard, the audit log and the loopback-only
endpoints. 29 checks.

## Whole-machine search (`find_files`)

If Everything's HTTP server is running, `find_files` answers "where is this file" in
milliseconds across every fixed drive, using Everything's NTFS index instead of a
directory walk. It is read-only, so clients that honour hints do not ask for
confirmation.

It does **not** widen what the file tools can open: the results carry absolute paths,
and `read` still refuses anything outside a configured root. The intended flow is
"find with `find_files`, then inspect with `shell` or add that directory as a workspace".

Everything's HTTP server is a separate service with its own exposure. On this machine
it listens on `0.0.0.0:23333` with no credentials and file download enabled, so anyone
on the LAN or tailnet can search the whole index. Bind it to `127.0.0.1` or set a
username/password in Everything → Tools → Options → HTTP Server.

## Safety model

Read this before exposing it to the internet.

- **Two isolated auth domains.**
  - **OAuth 2.1 (`/mcp`, recommended):** requires PKCE `S256` and operator approval with a 6-digit single-use pairing code from `/ui` (5 min TTL, locked after 6 failures). Tokens are 256-bit opaque values stored only as SHA-256 hashes in `.runtime/oauth.json`; refresh tokens rotate on every use with replay-triggered grant revocation. Revoke any client immediately in `/ui` or via `POST /oauth/revoke`.
  - **Legacy URL key (`/mcp/<key>`) & named clients (`-clients`):** anyone who obtains `.../mcp/<43-char-key>` can read, write and execute as your user. Treat it as a password (never put it in screenshots, issues or chat logs). Rotate immediately via `/ui` → **Reset key** or the tray's **Reset URL key…**; the old URL returns 404 immediately.
- **Not a sandbox.** Commands run with your user rights. Use a VM or a separate
  account for untrusted work.
- **The console (`/ui`) is loopback-only and cross-site protected.** Requests must
  come from loopback with a same-origin `Sec-Fetch-Site` (or none) and, for
  mutations, an `X-Local-UI: 1` header, so a random web page cannot toggle Funnel.
- **Path tools are confined to `--root`**, symlinks are resolved before the check, and
  `.git` / `.runtime` (including `secret.key`, `oauth.json`, `audit.jsonl`) / `.mcp-trash` are refused.
- **Delete hook:** commands containing a delete verb are inspected before running;
  targets outside the workspace, the workspace root itself, control files and
  shell-variable paths are refused. Deleting inside the workspace is allowed, or
  builds could not clean up. This is a heuristic, not a sandbox.
- **`apply_patch` refuses content containing `[REDACTED`.**
- **Output is decoded**, not redacted: if a file contains a secret, the model may see
  it. The audit log truncates and masks obvious credential patterns, but is not a
  guarantee.
- Child shells get a filtered environment (variables whose names look like
  `*_KEY` / `*_SECRET` / `*_TOKEN` / `*PASSWORD*` are dropped), `NO_COLOR=1`,
  `PYTHONUTF8=1` and `PYTHONIOENCODING=utf-8`.

## Platform notes

- Windows 10/11. Process trees are killed with a Job Object
  (`KILL_ON_JOB_CLOSE`) and `taskkill /T /F` as a fallback.
- On a Chinese-locale Windows, PowerShell output is forced to UTF-8 (input, output and
  pipeline encoding, no BOM); captured bytes that are still not valid UTF-8 are decoded
  as GB18030, because native tools such as `ping`, `ipconfig` and `cmd` ignore the
  console encoding.
- Non-interactive jobs get `NUL` as stdin. Without that, PowerShell shims such as
  `pi.ps1` (which test `$MyInvocation.ExpectingInput`) and `adb shell` block forever
  waiting for EOF.

## License

MIT. See [LICENSE](LICENSE).
