# Client compatibility

This server speaks plain MCP over Streamable HTTP (JSON-RPC 2.0 on `POST /mcp/<key>`,
`application/json` responses, no SSE required). Nothing in it is Gemini-specific, so
any MCP client that can reach an HTTP endpoint can use it.

## Transport matrix

| Client | Transport | Works | Notes |
|---|---|---|---|
| Gemini web/App (custom app / Developer Mode) | Streamable HTTP, **HTTPS required** | yes | Cloud-hosted client: needs a public tunnel. Strips `ImageContent` from tool results; text only. |
| claude.ai custom connectors | Streamable HTTP, HTTPS | yes | Same tunnel requirement. |
| Claude Code | stdio or HTTP | yes | HTTP works; stdio would need a `--stdio` mode we have not implemented. |
| Codex CLI | HTTP (`codex mcp add --url ...`) | yes | Supports DCR/OAuth; we use a path key, which it accepts as a plain URL. |
| Cursor / VS Code / Cline | HTTP `url` | yes | Set `"type": "http"`. |
| Any local client that only speaks stdio | — | **no** | Not implemented yet. A tiny stdio↔HTTP shim would cover it. |

## Behaviour differences that matter

- **Confirmation cards** are a client feature. Gemini shows Allow/Deny based on
  `destructiveHint` / `openWorldHint`; other clients may prompt differently or not at all.
- **Tool count limits** are not standardised. Stay well under ~15 tools.
- **Images**: several hosted clients drop image blocks; this server returns text only.
- **Auth**: hosted clients reach us over a tunnel and only carry the URL, so the path key
  is the whole credential. Local clients can pass the same URL.

## Naming

Because the client is not Gemini-specific, the project is named **web2local-mcp**
(neutral), not `gemini-*`. Gemini is the first target, not the definition.
