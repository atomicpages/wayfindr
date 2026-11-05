# Wayfindr — Domain Glossary

Use these terms consistently in code, docs, issues, and logs. If a term here is
wrong, fix it here first.

## Actors and processes

- **Wayfindr** — the product: an MCP gateway that holds credentials for many MCP
  servers and exposes them to agents through two meta-tools.
- **Daemon** — the single long-running Wayfindr process (`wayfindr serve`). It
  owns all upstream connections, credentials, the catalog, and token refresh.
  There is exactly one per machine (local mode).
- **Client** — anything that connects _to_ Wayfindr over MCP: Claude Code,
  Codex, Cursor, and other harnesses. Never call an upstream server a client.
- **Shim** — `wayfindr stdio`: a thin stdio↔HTTP forwarder for clients that only
  speak stdio. It holds no state and starts the daemon if it is not running.

## Connectors and tools

- **Connector** — one configured upstream MCP server: its name (the TOML table
  key), transport, and auth settings. The connector name is the stable
  identifier; renaming it is a remove plus an add.
- **Upstream** — the daemon's live connection to a connector. A connector exists
  in config whether or not an upstream is currently open.
- **Transport** — how an upstream is reached: `stdio` (connector has `command`),
  Streamable HTTP (connector has `url`), or legacy HTTP+SSE (fallback, or
  `transport = "sse"`).
- **Tool** — an upstream tool, always addressed by its **qualified name**
  `<connector>.<tool>` (e.g. `linear.create_issue`).
- **Meta-tools** — the only two tools Wayfindr exposes to clients:
  `search_tools` and `call_tool`.

## Catalog and search

- **Catalog** — the daemon's cached, persisted copy of every connector's tool
  definitions. Search runs against the catalog, never against live upstreams.
- **Catalog entry** — one tool's full definition (`name`, `title`,
  `description`, `inputSchema`, `outputSchema`, `annotations`) plus its content
  hash and, optionally, its embedding.
- **Content hash** — hash of the text that gets embedded. An entry is
  re-embedded only when its hash changes or the embedding model changes.
- **Sync** — fetching a connector's tool list and reconciling it into the
  catalog. Triggered at startup, on config reload, after successful auth, on
  upstream `list_changed`, every `refresh_interval` (HTTP connectors only), and
  each time a stdio connector is spawned.
- **Hybrid search** — one ranked result list fused (reciprocal-rank fusion) from
  fuzzy/full-text matches and embedding-similarity neighbors. With no embedding
  provider configured, hybrid search degrades to fuzzy-only.
- **Embedding provider** — any OpenAI-compatible `/v1/embeddings` endpoint.
- **Store** — the persistence backend. Exactly two: SQLite (default) and
  Postgres. Each store implements hybrid search itself.

## Auth and secrets

- **Credential** — what the daemon presents to an upstream: OAuth tokens, static
  headers (API keys), or nothing. Clients never see credentials.
- **Secret** — a sensitive value stored encrypted in the store, referenced from
  config as `${secret:<name>}`. Environment values are referenced as
  `${env:<NAME>}`.
- **Client token** — the bearer token clients present to the daemon. Generated
  by `wayfindr init`. Not to be confused with upstream OAuth tokens.
- **Discovery chain** — the ordered metadata lookups (protected-resource
  metadata, then authorization-server metadata, then legacy fallback) used to
  find an upstream's OAuth endpoints. See ADR 0007.
- **Lazy refresh** — access tokens are refreshed only when a call needs them and
  they are expired or within 60s of expiry, or after an upstream 401. Never on a
  background timer.
- **Step-up** — re-authorizing with a larger scope set after an upstream returns
  403 `insufficient_scope`.

## Connector states

Exactly one at a time; shown by `wayfindr status` and in `search_tools`'
`unavailable` list.

| State         | Meaning                                                                                    | Fixed by                                    |
| ------------- | ------------------------------------------------------------------------------------------ | ------------------------------------------- |
| `starting`    | Configured, first connect/sync not finished yet (startup, add, or reconfigure).            | Resolves on its own.                        |
| `ready`       | Synced and callable.                                                                       | —                                           |
| `needs_auth`  | No valid credential: never authorized, refresh failed, `url` changed, or step-up required. | User runs the auth flow; the connector then recovers by itself (Retry, or the next call on a new connection). |
| `auth_error`  | Auth cannot proceed as configured (no PKCE, no `client_id` and no DCR, issuer mismatch), or a `${secret:…}`/`${env:…}` value is missing. | User changes config, or sets the missing value (`wayfindr secret set`); the connector then recovers by itself. |
| `unreachable` | Transport-level failure (spawn failed, connection refused, timeout).                       | Retries automatically on next sync or call. |

## Errors

- **Kind** — the coarse class of a failure at a package seam (`needs_auth`,
  `missing_value`, `unreachable`, …). Each package owns its own closed set;
  callers match on it, never on error text.
- **Case** — the finer reason within a kind (`token_revoked`, `step_up`,
  `provider_error`, …). Also a closed set per package.
- **Verdict** — `upstream`'s single decision about what a use's outcome
  means: the connector state event, whether to drop the session, and the
  typed error the caller gets.
- **Advice** — a domain's user-facing reading of one of its errors: a summary,
  the action that fixes it, and an optional link. Produced next to the error
  by the domain that owns it; the gateway only renders it.
- **Provider code** — the raw error code an authorization server returned
  (e.g. Slack's `invalid_refresh_token`), kept sanitised alongside the case so
  errors stay useful for providers Wayfindr hasn't catalogued.
- **Inspector** — a per-provider rule that reads a token-endpoint response
  before the standard parser, for servers that bend RFC 6749 (e.g. HTTP 200
  with `"ok": false`).
