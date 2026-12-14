# Client compatibility

This server speaks standard MCP over Streamable HTTP (JSON-RPC 2.0, `application/json` responses, no SSE required) with two coexisting, strictly isolated authentication modes:

- **OAuth 2.1 (recommended):** `POST /mcp` with `Authorization: Bearer <access_token>` (RFC 9728 / 8414 discovery, RFC 7591 Dynamic Client Registration, mandatory PKCE `S256`, RFC 9207 `iss`, RFC 8707 `resource`, and 6-digit operator pairing code in `/ui`). See [OAUTH_SETUP.md](OAUTH_SETUP.md).
- **Legacy URL key / named client verifiers:** `POST /mcp/<key>` using `.runtime/secret.key` or `-clients` (`docs/MULTICLIENT.md`).

Nothing in `localuse` is Gemini-specific, so any MCP client that supports Streamable HTTP can drive the same binary.

## Transport matrix

| Client | Transport & Auth | Works | Notes |
|---|---|---|---|
| Gemini web/App (custom app / Developer Mode) | Streamable HTTP, **HTTPS required** (OAuth 2.1 `/mcp` or legacy `/mcp/<key>`) | yes | Cloud-hosted client: publish over Tailscale Funnel or an HTTPS reverse proxy. |
| claude.ai custom connectors | Streamable HTTP, **HTTPS required** (OAuth 2.1 `/mcp` or legacy `/mcp/<key>`) | yes | Supports RFC 9728/8414 discovery + DCR + PKCE `S256`. |
| Claude Code | Streamable HTTP (OAuth 2.1 `/mcp` or `/mcp/<key>`) | yes | Local HTTP works directly on `http://127.0.0.1:8787/mcp` even while a public tunnel is active. |
| Codex CLI | Streamable HTTP (`codex mcp add --url ...`) | yes | Supports both OAuth 2.1 DCR on `/mcp` and legacy `/mcp/<key>`. |
| Cursor / VS Code / Cline | Streamable HTTP (`"type": "http"`) | yes | Supports both OAuth 2.1 on `http://127.0.0.1:8787/mcp` and legacy `/mcp/<key>`. |
| MCP Inspector (browser) | Streamable HTTP + OAuth 2.1 (CORS enabled on discovery/OAuth/MCP) | yes | Set URL to `http://127.0.0.1:8787/mcp`; `WWW-Authenticate` is exposed via CORS. |
| Any local client that only speaks stdio | — | **no** | Not implemented yet. A tiny stdio↔HTTP shim would cover it. |

## Behaviour differences that matter

- **Confirmation cards** are a client feature. Clients that honour MCP tool annotations prompt based on `destructiveHint` / `openWorldHint`, which `localuse` lets you toggle per tool in `/ui`.
- **Tool count limits** are not standardised. `localuse` keeps a compact 10-tool surface (9 without Everything).
- **Media (`read`)**: images ≤ 3 MiB are returned as inline MCP `ImageContent` blocks plus a single-use 60 s temporary `download_url` (when a public/blob URL is active); larger images, MP4/WebM videos, and PDFs return a temporary `download_url`.
- **Auth isolation**: OAuth Bearer tokens are rejected on `/mcp/<key>` (`404`), and static/named URL keys are rejected as Bearer tokens on `/mcp` (`401`). Each OAuth client receives its own isolated `oauth_<hex>` job/snapshot identity.

## Naming

Because the client is not Gemini-specific, the project is named **localuse**
(neutral), not `gemini-*`. Gemini is the first target, not the definition.
