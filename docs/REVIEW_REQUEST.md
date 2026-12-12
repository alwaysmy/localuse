# Review request: web2local-mcp

Public repo: https://github.com/alwaysmy/web2local-mcp

A local MCP server (Go, single binary) that lets any MCP-capable AI client (Gemini web
custom apps first) read/edit files, run shell commands and start/kill background jobs on
a Windows machine. It is published through an HTTPS tunnel and authenticated by a
high-entropy path key.

Please review the code and call out anything that would break when a hosted client
connects, or that is unsafe. Concrete file/line references are much more useful than
general advice.

## What is already verified locally

`pwsh -File scripts/selftest.ps1` starts its own instance on a free port with a
throwaway workspace and runs 23 checks, all passing:

- `initialize` answers `2025-11-25`; batch JSON-RPC supported; stateless
  `application/json` responses (no SSE, so no flush/ buffering issue)
- `tools/list` — 12 tools, `readOnlyHint` / `destructiveHint` / `openWorldHint` all
  serialized including `false`
- read → patch → rollback round trip; stale `expected_sha256` rejected
- path escape, sibling-prefix (`..._evil`) and symlink escape rejected
- key file / audit log / `.git` refused by every file tool
- `format D:` denied by the command guard
- `shell_exec` returns a `job_id` in ~10 s for a 25 s command (no HTTP timeout)
- `job_query` byte-offset incremental read; long-poll on `wait_ms`
- `job_cancel` kills a `node` grandchild (Windows Job Object, `KILL_ON_JOB_CLOSE`)
- GBK output from `cmd.exe` decoded to UTF-8 on a Chinese-locale host
- non-interactive stdin is at EOF immediately (fixes `pi.ps1` and `adb shell` hangs)
- a detached grandchild does not keep the tool call alive
- `/health` and `/ui` reject non-loopback Host and any proxy header

## Where I would look first

1. **`main.go` / `tools.go`** — MCP framing. Is anything non-compliant for a strict
   hosted client? Error codes, `isError`, `initialize` shape, protocol version
   negotiation, unknown methods.
2. **`guard_delete.go`** — it is a heuristic, not a sandbox. Which destructive commands
   slip through, and which legitimate build commands does it wrongly block? Same
   question for `guard.go`.
3. **`jobs.go`** — concurrency: two jobs writing the same file, `job_input` racing with
   exit, `wait_ms` polling, the 50-job retention cap, and whether any path can leak a
   process or a file descriptor.
4. **`patch.go` / `snapshot.go`** — atomicity. Partial writes, rollback of a
   half-applied batch, CRLF handling, `append` semantics.
5. **`paths.go`** — is the "resolve deepest existing ancestor, then re-append" approach
   airtight on Windows (junctions, UNC, `\\?\`, 8.3 short names, case-insensitivity)?
6. **`tunnel.go` / `ui.go`** — the tunnel provider seam and the loopback-only console.

## Known limitations (not bugs to report)

- No OAuth; the path key is the whole credential. OAuth 2.1 + DCR + PKCE is planned.
- No local approval UI; confirmation is the client's own card.
- PowerShell 5.1 and `cmd.exe` are intentionally unsupported as shells.
- No `--stdio` mode yet, so stdio-only clients cannot use it.
- Only verified on this one Windows machine; no CI.

## Please answer

1. Anything that would make a hosted client (Gemini custom app, claude.ai) fail to
   connect or see the tools correctly.
2. Anything that would let a model escape the workspace or keep a process alive.
3. The three changes with the highest value/effort ratio.
