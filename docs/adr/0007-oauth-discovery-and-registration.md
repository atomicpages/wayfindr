# 0007 — OAuth discovery chain, client registration order, and redirect handling

Status: Accepted (2026-11-03)

## Context

Supporting MCP servers that don't implement DCR is Wayfindr's core value.
Real-world authorization servers vary: some have no RFC 8414 metadata, some
don't advertise PKCE, some report an `issuer` that doesn't match the URL it was
discovered at (e.g. Google), and some reject loopback redirect URIs.

## Decision

**Discovery.** Explicit endpoints in config (`authorization_server`,
`authorization_endpoint`, `token_endpoint`) override any step below.

1. Protected Resource Metadata (RFC 9728). Try, in order:
   - the `resource_metadata` URL from a 401's `WWW-Authenticate` header
   - `/.well-known/oauth-protected-resource/{mcp-path}`
   - `/.well-known/oauth-protected-resource`

   This provides `authorization_servers[]` (use the first) and
   `scopes_supported`.

2. Authorization server metadata. For an issuer with a path, try in order:
   - `/.well-known/oauth-authorization-server/{path}`
   - `/.well-known/openid-configuration/{path}`
   - `{path}/.well-known/openid-configuration`

   For an issuer without a path, try the first two at the root.

3. Legacy fallback (2025-03-26): treat the MCP origin as the authorization
   server. If it has no metadata, use the default `/authorize`, `/token`, and
   `/register` endpoints.

Discovered metadata is cached in the store and refetched after an auth failure.

**Issuer validation.** By default, the metadata's `issuer` must exactly match
the discovered issuer URL (RFC 8414 §3.3). A connector can set
`validate_issuer = false`. The daemon logs a warning each time it skips the
check.

**Scopes.** Use the `scope` from `WWW-Authenticate`, else the PRM
`scopes_supported`, else the `scopes` from config. Step-up is described in
ADR 0004.

**Resource indicator.** The `resource` parameter (RFC 8707) is sent on authorize
and token requests. A manual connector can set `resource_indicator = false`.

**PKCE.**

- Discovered connectors (no `client_id` in config): use S256 if
  `code_challenge_methods_supported` advertises it. Otherwise, move the
  connector to `auth_error`.
- Manual connectors (`client_id` set): `pkce` defaults to on, even without
  metadata. `pkce = false` is allowed only when `client_secret` is set.

**Client registration order.**

1. A pre-registered `client_id` from config. A `client_secret` without a
   `client_id` is a configuration error (amended 2026-11-04).
2. CIMD, only if the user sets `client_metadata_url` to a document they host and
   the authorization server advertises `client_id_metadata_document_supported`.
3. DCR via `registration_endpoint`.
4. Otherwise, `auth_error` ("register an app and set `client_id`").

**Redirect URI.** The default is `http://127.0.0.1:7777/oauth/callback`. A
connector can override it with `redirect_uri`, e.g. an ngrok URL for providers
that reject loopback addresses. The URI in effect is also the one used for DCR.
On any request whose `Host` is not loopback, the daemon serves only
`/oauth/callback`; `/mcp` and `/auth/*` refuse it. The callback must match a
pending, unexpired `state` issued by this daemon.

## Consequences

- Supports spec-compliant servers, 2025-03-26 servers, and bring-your-own-app
  providers.
- `validate_issuer = false` and `pkce = false` weaken security. They are opt-in,
  per connector, and logged.
- The project hosts no CIMD document. Revisit once a project domain exists.
