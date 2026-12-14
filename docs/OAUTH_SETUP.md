# OAuth 2.1 Configuration Guide

`localuse` supports **MCP OAuth 2.1** (RFC 9728 Protected Resource Metadata, RFC 8414 Authorization Server Metadata, RFC 7591 Dynamic Client Registration, PKCE `S256`, and a 6-digit operator pairing code) alongside the legacy URL-key endpoint.

## 1. Two Authentication Modes (Strict Isolation)

| Mode | Endpoint URL | Auth Mechanism | Use Case |
|---|---|---|---|
| **OAuth 2.1 (Recommended)** | `https://<host>/mcp` (or `http://127.0.0.1:8787/mcp`) | `Authorization: Bearer <access_token>` | Modern MCP clients with OAuth 2.1 discovery (Claude, Gemini, Cursor, VS Code, etc.) |
| **Legacy URL Key** | `https://<host>/mcp/<key>` | Static key in URL path (`.runtime/secret.key` or `clients.json`) | Existing clients without OAuth support |

Credential domains are strictly isolated:
- An OAuth access token is **rejected** on `/mcp/<key>` (`404`).
- The static URL key (or a named client token) is **rejected** as a Bearer token on `/mcp` (`401`).
- Both modes can be active simultaneously; each OAuth client is registered with an `mcp_<24 chars>` client ID and mapped to an isolated internal client identity (`oauth_<hex>`), so background jobs and snapshots are isolated per client.

## 2. Prerequisites

### Remote / Hosted Clients (Gemini, Claude.ai, etc.)
Hosted clients connect over HTTPS, so publish `localuse` through Tailscale Funnel (or a custom HTTPS reverse proxy configured in `/ui` → **连接与概览 → MCP 网络与公网接入通道**):

```powershell
tailscale funnel --bg 8787
tailscale funnel status
```

You can also toggle public access from the tray icon or `/ui` (`http://127.0.0.1:8787/ui`, or `http://<listen>/ui` when `-listen` is customized).

### Local Clients (Cursor, VS Code, Claude Code, MCP Inspector, etc.)
Local clients can connect directly to `http://127.0.0.1:8787/mcp` (or `http://<listen>/mcp`) **with or without** a public tunnel active — direct loopback requests automatically use the loopback origin for discovery and `resource` validation.

## 3. Connecting an OAuth 2.1 MCP Client

1. **Open the local operator console** at `http://127.0.0.1:8787/ui` (loopback only).
   - Under **连接与概览 → OAuth 接入**, copy the **OAuth MCP Endpoint** (`https://<host>/mcp` when public access is active, or `http://<listen>/mcp` locally).
   - Keep the **6-digit pairing code** visible (valid ~5 minutes; single-use).

2. **Add the MCP server in your client**:
   - **URL**: `https://<host>/mcp` (or `http://127.0.0.1:8787/mcp` locally; trailing `/mcp/` is also accepted).
   - **Transport**: Streamable HTTP.
   - **Authentication**: OAuth 2.1 (leave Client ID / Client Secret blank — `localuse` uses Dynamic Client Registration + PKCE `S256` with `token_endpoint_auth_method: "none"`).

3. **Approve in your browser**:
   - The client sends a request to `/mcp`, receives `401 Unauthorized` with `WWW-Authenticate: Bearer resource_metadata="https://<host>/.well-known/oauth-protected-resource"` (and `error="invalid_token"` when a stale/invalid Bearer token was sent), discovers `/oauth/register`, `/oauth/authorize`, and `/oauth/token`, and opens the consent page in your browser.
   - If the client sends an RFC 8707 `resource` parameter, it must match the MCP endpoint URL (`https://<host>/mcp` or, on direct loopback, `http://<listen>/mcp`).
   - Verify the **client name** and **redirect URI** shown on the consent page.
   - Enter the **6-digit pairing code** from `/ui` and click **授权并继续** (if you mistype the code before lockout, you can retry in place on the same consent page).
   - The server redirects back with `code`, `iss` (RFC 9207), and `state`; the client exchanges the code with PKCE `S256` and begins calling `/mcp` with `Authorization: Bearer <access_token>`.

## 4. Token Lifetimes, Rotation & Revocation

- **Access token**: 1 hour (`3600s`).
- **Refresh token**: 30 days, **rotated on every refresh** (the previous refresh token is invalidated immediately; replaying a rotated refresh token immediately revokes the entire grant per OAuth 2.1 §4.3.1).
- **Authorization code**: 2 minutes (`120s`), single-use. Replaying a consumed code immediately revokes all tokens issued from that code (OAuth 2.1 / RFC 6749 §4.1.2).
- **Registered DCR clients**: Unauthenticated registrations without an active grant expire after 24 hours (and are evicted oldest-first if the 256-client cap is reached). Clients with an active grant stay registered for the lifetime of their grant.
- **State file**: Persisted at `.runtime/oauth.json` (`0600` on Unix; stores SHA-256 hashes of tokens and codes, never plaintext). Protected from all MCP file tools (`protected_path`).

### Revoking Access
- **From `/ui`**: Open **连接与概览 → OAuth 接入 → 已授权客户端**, click **撤销** next to the grant. Access stops immediately.
- **Via RFC 7009**: `POST /oauth/revoke` with form body `token=<access_or_refresh_token>`.

## 5. Discovery & Endpoint Reference

| Endpoint | Method | Purpose |
|---|---|---|
| `/.well-known/oauth-protected-resource` | `GET` | RFC 9728 protected resource metadata (`resource: <base>/mcp`) |
| `/.well-known/oauth-protected-resource/mcp` | `GET` | Path-suffixed RFC 9728 alias |
| `/.well-known/oauth-authorization-server` | `GET` | RFC 8414 authorization server metadata |
| `/oauth/register` | `POST` | RFC 7591 Dynamic Client Registration (public PKCE clients) |
| `/oauth/authorize` | `GET` / `POST` | Consent page + 6-digit pairing code verification |
| `/oauth/token` | `POST` | `authorization_code` (PKCE `S256`) and `refresh_token` exchange |
| `/oauth/revoke` | `POST` | RFC 7009 token revocation |

## 6. Troubleshooting

- **Pairing code locked out**: After 6 consecutive wrong pairing codes, authorization is temporarily locked for 5 minutes. Click **重新生成配对码** in `/ui` to generate a fresh code and clear the lockout immediately.
- **`invalid_target` / `resource mismatch`**: Ensure the client is configured with `https://<host>/mcp` (matching the public URL shown in `/ui`), not `/mcp/<key>` or a different host.
- **Client stuck on old URL key**: Existing `/mcp/<key>` integrations keep working unchanged; you can migrate to `/mcp` at your own pace and later rotate the legacy key in `/ui` if you want to retire it.
