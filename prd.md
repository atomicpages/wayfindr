# Wayfindr

Connect all your MCP servers through one gateway.

Terms are defined in [GLOSSARY.md](GLOSSARY.md). Decisions and their reasoning are
in [docs/adr/](docs/adr/).

## Problem

Claude Code, Codex, and other harnesses handle MCP auth poorly. MCP servers that
don't support Dynamic Client Registration (DCR) often can't be used at all, or
need harness-specific plugins. Connecting many servers also floods the agent's
context with tool definitions.

## Solution

Wayfindr is a local MCP gateway daemon:

- It holds every connector's credentials, including OAuth for servers without
  DCR, and keeps them fresh.
- It exposes exactly two tools to clients: `search_tools`, which finds relevant
  tools by natural language or fuzzy match, and `call_tool`, which invokes them.

## Goals (v1)

- Connect stdio, Streamable HTTP, and legacy HTTP+SSE MCP servers.
- Speak MCP 2026-07-28, 2025-11-25, and 2025-06-18 to clients and upstreams.
  Older versions are best-effort. Versions are negotiated per side and bridged.
- Upstream auth types: OAuth/OIDC (DCR, a pre-registered client, or CIMD with a
  user-hosted document), API key (headers), and none.
- Hybrid tool search with optional, configurable embeddings.
- SQLite (default) and Postgres with pgvector.
- A single static binary.

## Non-goals (v1)

- Proxying resources, prompts, sampling, elicitation, or roots.
- Multi-user or team server mode. The data model carries a user dimension so
  this can be added later.
- Hosting a public CIMD document.
- An audit log of tool calls.
- Pinned tools exposed directly in `tools/list`.

## Architecture

- **Daemon** (`wayfindr serve`): Go, one per machine. It serves Streamable HTTP
  on `127.0.0.1:7777` and owns every upstream, credential, and the catalog. See
  ADR 0002 and ADR 0003.
- **Shim** (`wayfindr stdio`): forwards stdio to the daemon and starts the
  daemon on demand.
- **Store**: SQLite or Postgres. Holds the catalog, embeddings, encrypted
  secrets and tokens, and cached OAuth metadata. See ADR 0005.

## Functional requirements

### Client-facing tools (ADR 0001)

`search_tools`

| Param        | Type     | Default | Notes                                   |
| ------------ | -------- | ------- | --------------------------------------- |
| `query`      | string   | —       | Required. Natural language or keywords. |
| `page`       | int      | 1       | 1-based.                                |
| `size`       | int      | 5       | Maximum 10.                             |
| `connectors` | string[] | all     | Optional filter.                        |

Response:

```json
{
  "tools": [
    {
      "name": "linear.create_issue",
      "title": "…",
      "description": "…",
      "inputSchema": {},
      "outputSchema": {},
      "annotations": {}
    }
  ],
  "page": 1,
  "size": 5,
  "has_more": true,
  "unavailable": [
    {
      "connector": "slack",
      "status": "needs_auth",
      "summary": "The connector has not been authorized yet.",
      "action": "Open the link to authorize it.",
      "link": "http://127.0.0.1:7777/auth/slack"
    }
  ]
}
```

Each `unavailable` entry is a connector that is not ready: its state, and
the same advice `wayfindr status` shows for it (a summary, the action that
fixes it, and the link that starts the auth flow when there is one).

`call_tool(name, arguments)`

- Validates `arguments` against the cached `inputSchema`, then forwards the
  call.
- Returns the upstream `CallToolResult` unchanged.
- Gateway-side failures come back as `isError: true` results with an actionable
  message. A `needs_auth` failure includes an
  `http://127.0.0.1:7777/auth/<connector>` link.
- Default timeout is 120s, configurable per connector.

### Search and indexing (ADR 0005)

- Hybrid ranking: fuzzy/full-text matches plus embedding neighbors above a
  similarity floor, fused with reciprocal-rank fusion. Ranking is deterministic
  so pages are stable.
- Embeddings are optional. The provider is any OpenAI-compatible
  `/v1/embeddings` endpoint. With no provider, or when it's unreachable, search
  is fuzzy-only.
- Text embedded per tool: the qualified name, title, description, and parameter
  names and descriptions. A tool is re-embedded only when its content hash
  changes. Changing the model or dimensions re-embeds everything.
- Sync triggers:
  - startup
  - config reload
  - successful auth
  - upstream `list_changed`
  - every `refresh_interval` (default 1h; HTTP connectors only; honors server
    cache hints)
  - each stdio spawn

### Upstream connections (ADR 0003)

- Startup connects and syncs every connector.
- Stdio upstreams are spawned on demand and stopped after 10 minutes idle. HTTP
  upstreams reconnect lazily.
- A `url` connector tries Streamable HTTP first and falls back to legacy SSE on
  a 4xx. `transport = "sse"` forces SSE.
- No sampling, elicitation, or roots capability is advertised to upstreams.
  Upstream requests for them are declined.

### Upstream auth (ADR 0004, ADR 0007)

- OAuth discovery chain, client registration order, PKCE rules, issuer
  validation (`validate_issuer = false` opt-out), resource indicators, and
  redirect URI handling are as specified in ADR 0007.
- Tokens are refreshed lazily: when the token expires within 60s, or after a 401
  (followed by one retry). Refresh is single-flight per credential. Refresh
  failure sets `needs_auth`. A 403 `insufficient_scope` triggers step-up.
- `wayfindr auth <connector>` opens the browser for the authorization-code flow.
  The `/auth/<connector>` daemon URL starts the same flow.

### Client auth (ADR 0003)

- The daemon binds to loopback only and validates `Origin`.
- Clients send a bearer client token generated by `wayfindr init`.
- On non-loopback `Host` headers (e.g. via ngrok), the daemon serves only
  `/oauth/callback`.

### Configuration (ADR 0006)

`~/.config/wayfindr/wayfindr.toml` is hot-reloaded.

```toml
[server]
listen = "127.0.0.1:7777"

[storage]
driver = "sqlite"                         # or "postgres"
dsn    = "~/.local/share/wayfindr/wayfindr.db"

[embedding]                               # omit this table → fuzzy-only search
base_url   = "http://localhost:11434/v1"
model      = "qwen3-embedding"
dimensions = 1024

[index]
refresh_interval = "1h"

[connectors.linear]                       # OAuth, discovered (DCR)
url  = "https://mcp.linear.app/mcp"
auth = { type = "oauth" }

[connectors.slack]                        # OAuth, bring your own app
url = "https://mcp.slack.com/mcp"
[connectors.slack.auth]
type          = "oauth"
client_id     = "1234.5678"
client_secret = "${secret:slack_client_secret}"
scopes        = ["channels:read", "chat:write"]
# redirect_uri = "https://abc.ngrok.app/oauth/callback"
# validate_issuer = false

[connectors.exa]                          # API key
url     = "https://mcp.exa.ai/mcp"
headers = { "x-api-key" = "${env:EXA_API_KEY}" }

[connectors.deepwiki]                     # no auth
url = "https://mcp.deepwiki.com/mcp"

[connectors.fs]                           # stdio
command = "npx"
args    = ["-y", "@modelcontextprotocol/server-filesystem", "~/code"]
env     = { LOG_LEVEL = "warn" }
```

- `${env:X}` reads an environment variable. `${secret:X}` reads a secret
  encrypted in the store (AES-GCM, with the key from the OS keychain or
  `WAYFINDR_SECRET_KEY`).
- On reload, a removed connector's catalog entries are dropped but its
  credentials are kept. A changed `url` sets `needs_auth`.

### CLI

| Command                            | Purpose                                                                                |
| ---------------------------------- | -------------------------------------------------------------------------------------- |
| `wayfindr init`                    | Write the default config, create the encryption key, print the client token.           |
| `wayfindr serve`                   | Run the daemon.                                                                        |
| `wayfindr stdio`                   | The stdio shim for clients.                                                            |
| `wayfindr auth <connector>`        | Run the OAuth flow.                                                                    |
| `wayfindr auth revoke <connector>` | Delete the stored credentials.                                                         |
| `wayfindr secret set <name>`       | Store a secret.                                                                        |
| `wayfindr status`                  | Show connector states with what to do about each, tool counts, last sync, token expiry, and orphaned credentials. `--json` prints each connector's name, state, since, advice, tools, last sync, and token expiry. |
| `wayfindr service install`         | Register a launchd or systemd user unit.                                               |

### Observability

- Structured JSON logs via zerolog, to stderr or to a file when running as a
  service.
- Each time a weakened-security option (`validate_issuer = false`,
  `pkce = false`) is used, a warning is logged.

## Distribution

GoReleaser binaries (darwin, linux, and windows; amd64 and arm64) and a Homebrew
tap.

## Known risks

- Some providers reject `http` loopback redirects. Those users need an HTTPS
  tunnel and `redirect_uri`.
- Harness per-tool permission rules only see `call_tool`.
- New spec revisions depend on how fast the Go SDK adds them.
