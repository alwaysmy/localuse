# OAuth 2.1 + DCR + PKCE + 6-Digit Pairing Code Implementation Spec

Working branch: `feat/oauth21` (in this worktree only; DO NOT touch the main worktree or restart the running `localuse` service).

## Requirements

Implement MCP Authorization (2025-03-26 / 2025-11-25) for `localuse`:

1. **Discovery Metadata Endpoints**:
   - `GET /.well-known/oauth-protected-resource` and `GET /.well-known/oauth-protected-resource/mcp`: RFC 9728 metadata (`resource`, `authorization_servers`, `bearer_methods_supported: ["header"]`).
   - `GET /.well-known/oauth-authorization-server`: RFC 8414 metadata (`issuer`, `authorization_endpoint`, `token_endpoint`, `registration_endpoint`, `revocation_endpoint`, `response_types_supported: ["code"]`, `grant_types_supported: ["authorization_code", "refresh_token"]`, `code_challenge_methods_supported: ["S256"]`, `token_endpoint_auth_methods_supported: ["none"]`).

2. **Dynamic Client Registration (RFC 7591)**:
   - `POST /oauth/register`: validate `redirect_uris` (must be `https://` or loopback `http://127.0.0.1` / `http://localhost` / `http://[::1]`), issue random `client_id`, persist registered clients to `.runtime/oauth.json`.

3. **Authorization Endpoint + 6-Digit Pairing Code + Mandatory PKCE (S256)**:
   - `GET /oauth/authorize`: validate `response_type=code`, registered `client_id`, exact `redirect_uri` match, `code_challenge` + `code_challenge_method=S256` (mandatory PKCE), `resource` (if supplied, must match server MCP resource). Render a clean HTML consent page showing client name, redirect URI, CSRF token, and an input for the 6-digit pairing code shown in `/ui`.
   - `POST /oauth/authorize`: verify CSRF token and 6-digit pairing code using constant-time comparison (with TTL, e.g. 5 minutes, and max failed attempts rate-limit/lockout or auto-rotation). On approval, issue single-use short-lived authorization code bound to `client_id`, `redirect_uri`, `code_challenge`, `resource`, and redirect to `redirect_uri` with `code` and `state`.

4. **Token & Revocation Endpoints**:
   - `POST /oauth/token`:
     - `grant_type=authorization_code`: verify PKCE S256 `code_verifier`, exact `redirect_uri`, `client_id`, and single-use auth code (if a used code is replayed, revoke any tokens previously issued for that code!).
     - `grant_type=refresh_token`: verify refresh token and perform refresh token rotation (old refresh token invalidated).
     - Issue 256-bit opaque `access_token` + `refresh_token`; persist only SHA-256 hashes of tokens at rest in `.runtime/oauth.json`.
   - `POST /oauth/revoke`: RFC 7009 token revocation (revokes access or refresh token).

5. **MCP Auth & Multi-Client Isolation**:
   - Add `/mcp` endpoint authenticated via `Authorization: Bearer <token>`. When missing/invalid/expired, return `401 Unauthorized` with `WWW-Authenticate: Bearer resource_metadata="<base>/.well-known/oauth-protected-resource"`.
   - Map each OAuth `client_id` to a stable `ClientID` in `client_identity.go` so job isolation works seamlessly per OAuth client.
   - Preserve existing `/mcp/<key>` URL path key authentication for backward compatibility.
   - Add `.runtime/oauth.json` to `protectedPaths` so MCP tools can never read or modify it.

6. **Local Console `/ui` Integration**:
   - Add an OAuth section in `/ui` (and loopback-only `/ui/api/oauth/...` endpoints) showing:
     - Current 6-digit pairing code, expiration countdown, and a "Regenerate" button.
     - OAuth MCP endpoint URL (`<base>/mcp`).
     - List of authorized OAuth clients/grants with a "Revoke" button.

7. **Tests & Git Commit**:
   - Add comprehensive tests in `oauth_test.go` covering discovery, DCR validation, PKCE S256 success & failure, pairing code verification & brute-force limit, auth code single-use & replay revocation, refresh token rotation, `/mcp` Bearer auth & `401 WWW-Authenticate`, `/mcp/<key>` backward compatibility, `.runtime/oauth.json` protection, and multi-client isolation.
   - Run `go test ./...` in this worktree and ensure all tests pass (including `TestSubprocessesUseHiddenCmd` and `uijs_test.go`).
   - Commit cleanly on branch `feat/oauth21` (do not push, do not touch `main`). Remove `OAUTH_SPEC.md` or keep it out of the commit if unnecessary — actually keep `OAUTH_SPEC.md` untracked or in `docs/OAUTH_SPEC.md`, up to you, just keep `git status` clean.
