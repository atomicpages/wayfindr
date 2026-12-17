# How It Works

```text
 Claude Code ─┐                       ┌─ linear   (Streamable HTTP, OAuth)
 Codex ───────┼─ stdio shim ─┐        ├─ slack    (Streamable HTTP, OAuth)
 Cursor ──────┘              ▼        ├─ exa      (HTTP, API key)
 any MCP client ─ HTTP ─► Wayfindr ───┼─ fs       (stdio)
                         daemon       └─ legacy   (HTTP+SSE)
                           │
                         store: catalog, embeddings,
                         encrypted secrets and tokens
```

This page is for contributors. It says how each part of Wayfindr is built and
which packages under
[`internal/`](https://github.com/atomicpages/wayfindr/tree/main/internal) hold
it. What each concept is, and why it exists, is taught in [Learn](../learn/).
The [decision records](../adr/) explain why each part is built the way it is.

## One daemon

Two gateways that hold the same OAuth token race to refresh it. With a rotating
refresh token, the loser presents a spent token and the provider signs you out.
So one process, the daemon, owns every upstream, credential, and refresh. See
[The daemon](../learn/daemon#the-daemon) and
[ADR 0003](../adr/0003-single-daemon).

`internal/daemon` wires the daemon together. `internal/daemonlock` holds an OS
file lock in the data directory, so a second daemon on it refuses to start.
`internal/httpd` serves the listener and its Host, Origin, and bearer guards.
`internal/shim` is [`wayfindr stdio`](../reference/cli#wayfindr-stdio): a stateless stdio server that forwards
each request to [`/mcp`](../reference/http#mcp), and starts the daemon through `internal/daemonctl` when
none answers. `internal/clienttoken` reads and checks client tokens. See
[Clients and the shim](../learn/daemon#clients-and-the-shim) and
[ADR 0012](../adr/0012-scoped-client-tokens).

## Connectors and upstreams

`internal/upstream` owns each connector's lifecycle: its
[transport](../learn/connectors#transports), its state machine, and the calls
it forwards. Each side negotiates its own MCP version, and the manager keeps the
upstream's session, so one daemon bridges a new client to an old server. It
relays elicitation, and doesn't proxy resources, prompts, sampling, or roots. See
[Connectors and upstreams](../learn/connectors#connectors-and-upstreams) and
[ADR 0008](../adr/0008-relay-elicitation).

## The catalog and search

`internal/catalog` syncs each connector: it turns the tool list into catalog
entries, applies the tools list, and embeds each entry when an embedding
provider is set. The store runs the search itself: `internal/store/sqlite` with
an in-memory index, `internal/store/postgres` in SQL. Search is lexical, and
hybrid only when an embedding provider is set. [`search_tools`](../reference/meta-tools#search-tools) reads the
catalog, never the upstreams. See [The catalog](../learn/search#the-catalog),
[Hybrid search](../learn/search#hybrid-search), and
[ADR 0005](../adr/0005-store-owns-hybrid-search).

`internal/gateway` serves the two meta-tools to clients. [`call_tool`](../reference/meta-tools#call-tool) checks the
arguments against the tool's cached input schema, forwards the call to the
upstream, records it in the call log, and returns the result unchanged. Its own
failures come back as tool results with `isError: true`. See
[The two meta-tools](../learn/search#the-two-meta-tools) and
[ADR 0001](../adr/0001-two-meta-tools).

## Limiting what agents reach

`internal/gateway` applies every layer of narrowing on each request, in
[`search_tools`](../reference/meta-tools#search-tools) and [`call_tool`](../reference/meta-tools#call-tool) alike, from the narrowing that
`internal/config` builds out of the client token, the tools list, a profile,
and a project scope. Approval gates run in the gateway after those layers and
before the upstream is called; their queue lives in memory, so a restart drops
it. See [Narrowing](../learn/narrowing#narrowing),
[Approval gates](../learn/narrowing#approval-gates),
[ADR 0009](../adr/0009-tool-policy-in-the-gateway),
[0010](../adr/0010-project-scopes), [0011](../adr/0011-named-profiles),
[0012](../adr/0012-scoped-client-tokens), and
[0024](../adr/0024-approval-gates-on-remote-clients).

## Credentials

`internal/auth` holds each connector's credential: OAuth discovery,
registration, the token source, and the sign-in flows. It refreshes a token
only when a call needs it, one refresh at a time per credential.
`internal/resolve` resolves [`${secret:…}`](../reference/configuration#templates) and [`${env:…}`](../reference/configuration#templates) references, and
`internal/secrets` seals secrets, tokens, and registered clients under the
master key. `internal/oauthserver` is Wayfindr's own authorization server for
cloud agents. See [Credentials](../learn/credentials),
[ADR 0004](../adr/0004-lazy-single-flight-refresh),
[ADR 0007](../adr/0007-oauth-discovery-and-registration), and
[ADR 0022](../adr/0022-authorization-server-for-remote-clients).

## Connector states

The state machine lives in `internal/upstream`. When a fix lands, such as a
stored token or secret, `internal/daemon` reconnects the affected connectors at
once and waits for their first sync, so the command that made the fix can
report them. See [Connector states](../learn/connectors#connector-states).

## Configuration and reload

`internal/config` decodes and validates `wayfindr.toml` and diffs one config
against the next. `internal/daemon` watches the file and applies each save to
what changed, so untouched connectors keep their upstreams. An invalid save
leaves the last good config running. [Reloading](../reference/configuration#reloading)
lists what each change does. See [ADR 0006](../adr/0006-toml-config).

## Storage

`internal/store` defines the store: the catalog, the embeddings, the sealed
secrets and credentials, the hashes of scoped client tokens, and the call log.
`internal/store/sqlite` is the default; `internal/store/postgres` uses
pgvector. Each runs hybrid search itself. See
[The call log](../learn/observing#the-call-log) and
[Storage](../guide/storage).

## Source layout

Wayfindr is one Go module, with `cmd/wayfindr` calling into packages under
[`internal/`](https://github.com/atomicpages/wayfindr/tree/main/internal).
Dependencies point one way, from the CLI through the daemon down to the store,
secrets, and config, and events travel back up through callbacks that the daemon
wires together. The full technical design, with the package map, is
[docs/internal/design.md](https://github.com/atomicpages/wayfindr/blob/main/docs/internal/design.md)
in the repository.
