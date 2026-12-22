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

   > **Gemini: clear any pre-filled credentials first.** In the Gemini app's
   > *连接到 MCP 服务器* dialog, expand **其他设置 / Additional settings** and check
   > the **客户端 ID / Client ID** and **客户端密钥 / Client Secret** fields. Gemini
   > remembers values from previously configured connectors, so a stale ID from
   > another integration (for example a GitHub OAuth App ID, which looks like
   > `Ov23li…`) is often already sitting in the box. **Clear both fields** before
   > clicking **下一步**. A non-empty Client ID switches Gemini into manual
   > registration mode, and it will send that ID to `/oauth/authorize` — where
   > this server rejects it with `invalid_request: unregistered client_id or
   > redirect_uri`, because it never issued that ID. With both fields empty,
   > Gemini registers dynamically and everything works. See
   > [Troubleshooting](#6-troubleshooting) if it still fails.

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

- **`invalid_request: unregistered client_id or redirect_uri`** on `/oauth/authorize`:
  the client presented a `client_id` this server never issued. This almost always
  means the client skipped dynamic registration and reused a credential from a
  previous integration — see the Gemini note in section 3. Check
  `.runtime/audit.jsonl` for an `oauth_authorize` event with
  `"code":"unregistered_client"`: it records both the rejected `client_id` and
  the `redirect_uri` the client wanted, which tells you which half did not match.
  If there is no `oauth_register` event at all around the same time, the client
  never attempted registration.
- **403 `access_denied` (`pairing_closed`) on `/oauth/register` or `/oauth/authorize`**:
  Public OAuth pairing is locked by default (`require_pairing_window: true`) so
  unsolicited internet traffic cannot probe DCR or authorization endpoints.
  Open a temporary 5-minute pairing window from the Windows tray (**Open OAuth
  pairing (5m)**) or `/ui` (**开放公网配对（5 分钟）**); issuing a remote
  authorization code automatically re-locks the window. Existing authorized
  clients continue refreshing tokens (`/oauth/token`) and calling `/mcp`
  normally while locked. If you prefer public pairing to remain always open,
  turn off **公网配对默认锁定** in `/ui`. Note that if you put a reverse proxy
  on the same machine, configure it to forward `Host` or `X-Forwarded-For` so
  remote traffic is not misidentified as loopback.
- **Concurrent token refresh (`token_refresh_grace`)**:
  Rotated refresh tokens have a 20-second in-memory idempotency grace window
  for the same `client_id` and `resource` to absorb concurrent multi-tab
  refreshes and network retries. Once a newer refresh token is used in a
  subsequent rotation, earlier grace entries for that grant are invalidated and
  replaying older tokens triggers full grant revocation (OAuth 2.1 §4.3.1).
- **Pairing code locked out**: After 6 consecutive wrong pairing codes, authorization is temporarily locked for 5 minutes. Click **重新生成配对码** or **开放公网配对（5 分钟）** in `/ui` to generate a fresh code and clear the lockout immediately.
- **`invalid_target` / `resource mismatch`**: Ensure the client is configured with `https://<host>/mcp` (matching the public URL shown in `/ui`), not `/mcp/<key>` or a different host.
- **Client stuck on old URL key**: Existing `/mcp/<key>` integrations keep working unchanged; you can migrate to `/mcp` at your own pace and later rotate the legacy key in `/ui` if you want to retire it.

## 7. OAuth Audit Events

Every OAuth decision is written to `.runtime/audit.jsonl`, because a failed
authorization never reaches `/mcp` and would otherwise leave no server-side
trace at all. Events are `oauth_register`, `oauth_authorize`, `oauth_token` and
`oauth_revoke`; each carries `client_id`, a `code` naming the outcome, and `ok`.

| `code` | Meaning |
|---|---|
| `registered` | Client registered; `detail` holds `<name> -> <redirect_uris>` |
| `invalid_redirect_uri` | Registration rejected; `detail` holds the offending URI |
| `invalid_client_metadata` | Registration rejected due to malformed body or unsupported metadata |
| `too_many_clients` | Registration rejected because the registered-client cap is full of active grants |
| `pairing_closed` | Public `/oauth/register` or `/oauth/authorize` rejected because the public pairing window is locked |
| `unregistered_client` | Authorization requested or submitted with an unknown/expired `client_id` or `redirect_uri`; `detail` holds the `redirect_uri` |
| `unsupported_response_type`, `pkce_required`, `invalid_code_challenge` | Authorization request rejected due to invalid OAuth/PKCE parameters |
| `invalid_target` | Authorization or token refresh rejected because `resource` does not match this server |
| `csrf_expired` | Consent POST rejected because the pending CSRF token is missing or expired |
| `consent_shown` / `code_issued` | Consent page served / authorization code issued |
| `pairing_rejected` / `pairing_locked` | Wrong pairing code / lockout after 6 failures |
| `token_issued` / `token_refreshed` / `token_refresh_grace` | Code exchanged / access token refreshed (stable refresh token for confidential clients; rotated with 5m in-memory idempotency grace window for public clients, with overlapping access-token validity) / concurrent refresh served idempotently within the grace window |
| `mixed_client_auth`, `invalid_client_auth` | Client authentication rejected (mixed Basic+form credentials, wrong `client_secret`, or mismatched `token_endpoint_auth_method`) |
| `code_replay`, `refresh_replay` | Reuse detected; the grant was revoked |
| `missing_parameters`, `missing_refresh_token`, `unsupported_grant_type` | Token request rejected due to missing parameters or unsupported `grant_type` |
| `invalid_code_verifier`, `pkce_failed`, `invalid_or_expired_code`, `client_or_redirect_mismatch`, `resource_mismatch`, `too_many_grants` | Authorization code token exchange rejected |
| `invalid_refresh`, `refresh_client_mismatch` | Refresh token exchange rejected |
| `revoked` | RFC 7009 token revocation processed (`ok: true` when a matching grant was revoked) |

Tokens, authorization codes, PKCE verifiers and client secrets are **never**
logged. Where a credential has to be identifiable for correlation, only a
12-character SHA-256 prefix is stored in the `credential` field.
