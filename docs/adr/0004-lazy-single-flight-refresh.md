# 0004 — Refresh OAuth tokens lazily, single-flight per credential

Status: Accepted (2026-11-03)

## Context

Providers differ: some send no `expires_in`, some rotate refresh tokens on every
use (Google, Atlassian), and some revoke tokens early. Keeping every token "hot"
on a timer burns refreshes for connectors nobody is using.

## Decision

- Before an upstream call, if the access token is expired or within 60s of
  expiry, refresh it with the refresh token.
- On an upstream 401, refresh once and retry the call once.
- Refreshes are single-flight per credential. Concurrent callers wait for the
  in-flight refresh and use its result, so a rotated refresh token is never
  spent twice.
- If the refresh fails (`invalid_grant` or similar), the connector moves to
  `needs_auth`. `call_tool` returns an error containing a daemon URL
  (`/auth/<connector>`) that starts the auth flow.
- On 403 `insufficient_scope`, the connector moves to `needs_auth` with the
  larger scope set (step-up).

## Consequences

- No background refresh scheduler.
- The first call after a long idle period pays one token round trip.
- Correctness depends on the single daemon (ADR 0003). Multi-replica server mode
  will need a DB-level lock, such as a Postgres advisory lock.
