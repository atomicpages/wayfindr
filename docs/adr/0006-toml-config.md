# 0006 — Declarative TOML config; secrets live encrypted in the store

Status: Accepted (2026-11-03)

## Context

Users want connectors in their dotfiles. Tokens and API keys must not end up in
those dotfiles.

## Decision

- `wayfindr.toml` is the source of truth for connectors and settings, and is
  hot-reloaded. TOML was chosen over YAML: indentation mistakes can't silently
  break it, Codex users already know it, and keyed tables
  (`[connectors.<name>]`) make connector names unique by construction.
- A connector with `url` is remote. A connector with `command` is stdio. API-key
  auth is just a `headers` table.
- Values can reference `${env:NAME}` or `${secret:name}`. Secrets (set with
  `wayfindr secret set`), OAuth tokens, and client secrets are stored encrypted
  with AES-GCM. The key comes from the OS keychain in local mode, or from
  `WAYFINDR_SECRET_KEY` in server mode.
- On reload:
  - A **removed** connector's catalog entries are deleted immediately, but its
    credentials are kept until `wayfindr auth revoke <name>`.
  - A changed **`url`** sets the connector to `needs_auth`, because tokens are
    bound to the old resource (RFC 8707).
  - Other changes cause a reconnect and a sync.

## Consequences

- Temporarily commenting out a connector doesn't force re-authentication.
- Removed connectors' credentials stay around until revoked explicitly.
  `wayfindr status` should list them.
