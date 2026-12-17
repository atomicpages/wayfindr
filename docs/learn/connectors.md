# Connectors

A connector is one MCP server you've told Wayfindr about. This page covers how
the [daemon](./daemon#the-daemon) reaches each one, how its tools are
named, and how to read the state it's in.

## Connectors and upstreams

Today each client keeps its own list of MCP servers: `.mcp.json` for Claude
Code, `~/.cursor/mcp.json` for Cursor, `~/.codex/config.toml` for Codex. Add a
server, and you add it three times, in three formats.

A **connector** is one MCP server, listed once, in Wayfindr's config: a
[`[connectors.<name>]`](../reference/configuration#connectors-name) table in
`wayfindr.toml`. The table key is the connector's name and its stable identity.
Renaming a connector removes it and adds a new one.

The **upstream** is the daemon's live connection to a connector. A connector
exists in the config whether an upstream is open or not.

```toml
[connectors.deepwiki]
url = "https://mcp.deepwiki.com/mcp"
```

[`wayfindr connector add`](../reference/cli#wayfindr-connector-add) writes that
table for you, and
[`wayfindr connector import`](../reference/cli#wayfindr-connector-import) copies
the servers a client already has:

```sh
wayfindr connector add deepwiki --url https://mcp.deepwiki.com/mcp
wayfindr connector import claude-code --dry-run
```

The daemon picks up the change and connects. Every client now sees the new
connector's tools. To add, fix, or remove one, see [Connectors](../guide/connectors).

## Transports

Some MCP servers are programs on your machine. Others are web services. Each
kind speaks MCP over a different channel.

A **transport** is how the daemon reaches an upstream. A connector names
exactly one of [`command`](../reference/configuration#command) or
[`url`](../reference/configuration#url), and that picks it:

- **stdio**: the connector has [`command`](../reference/configuration#command).
  The daemon starts the program and talks MCP to it over stdin and stdout. It
  stops a process that sits idle and starts it again on the next call.
- **Streamable HTTP**: the connector has [`url`](../reference/configuration#url).
  The daemon sends MCP requests to that address.
- **Legacy HTTP+SSE**: the transport older servers speak. The daemon falls back
  to it on its own when a [`url`](../reference/configuration#url) server turns down Streamable HTTP.
  [`transport = "sse"`](../reference/configuration#transport) skips the attempt.

```toml
[connectors.fs]
command = "npx"
args    = ["-y", "@modelcontextprotocol/server-filesystem", "~/code"]

[connectors.deepwiki]
url = "https://mcp.deepwiki.com/mcp"

[connectors.legacy]
url       = "https://example.com/sse"
transport = "sse"
```

::: details Each side speaks its own MCP version
Your client and each upstream negotiate their MCP versions separately. A client
on 2026-07-28 can call a tool on a server that only speaks 2025-06-18: the
daemon keeps the server's session and bridges the two.
[Compatibility](../reference/compatibility#mcp-protocol-versions) lists the
versions.
:::

::: details A stdio server runs in the daemon's environment
A stdio process gets the daemon's environment, not your shell's. A daemon that
runs as a login service or that the shim started may not have your shell's
variables or `PATH`. Wayfindr's own
[`WAYFINDR_*` variables](../reference/paths-and-environment#environment-variables)
are always left out.
See [What stdio connectors see](../reference/paths-and-environment#what-stdio-connectors-see).
:::

How each transport behaves in detail, with its timeouts and the idle stop, is in
[Connectors](../guide/connectors#stdio).

## Qualified tool names

Two of your servers each have a tool called `search`. Your agent sees one name
and can't tell which server it means.

Every tool is addressed by its **qualified name**, `<connector>.<tool>`. The
`create_issue` tool of the `linear` connector is `linear.create_issue`. The
connector name makes every tool name unique, across every server you connect:

```text
linear.create_issue
exa.search
deepwiki.search
```

A connector name has no dots and no capitals, so the first dot always splits
the two parts. The full rule is in
[Connector names](../reference/configuration#connector-names). Pick short, stable
names: they appear in every search result and every call.

[Search and the two tools](./search) shows how an agent finds a tool and
calls it by this name.

## Connector states

A server goes down, or a token runs out in the middle of the week. Your agent
sees a tool vanish or a call fail, and you're left to guess why.

Every connector has a **connector state**, exactly one at a time:

| State         | What it means                                                                                                                                                                                                                                                                |
| ------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `starting`    | The connector is configured, and its first connect and sync haven't finished: at startup, after you add it, or after you change it. It resolves on its own.                                                                                                                  |
| `ready`       | Connected and synced. Its tools can be called.                                                                                                                                                                                                                               |
| `needs_auth`  | The connector uses [sign-in](./credentials) and has no valid token: never signed in, the refresh failed, you revoked it, its [`url`](../reference/configuration#url) or OAuth client changed, or a tool needs more scopes. You fix it by signing in.                                                    |
| `auth_error`  | Auth can't work as configured: a secret or environment value it refers to is missing, the provider refused an [unattended grant](./credentials), or the server can't do what the config asks. Signing in won't help. You fix it in the config, or by setting the missing value.                          |
| `unreachable` | The transport failed: the program didn't start, the connection was refused, or it timed out. Wayfindr tries again on the next call or sync.                                                                                                                                 |

The difference between the two auth states is who acts. `needs_auth` waits for
you in a browser. `auth_error` waits for a change to the config or a stored
value.

Every state but `ready` comes with **advice**: a summary, the action that fixes
it, and a link when there is one. [`wayfindr status`](../reference/cli#wayfindr-status)
shows each connector's state and advice:

```text
CONNECTOR   STATE       TOOLS  LAST SYNC
fake        ready       1      2026-11-07T06:22:06Z
linear      needs_auth  0      never
needsecret  auth_error  0      never

linear: The connector has not been authorized yet.
  Open the link to authorize it.
  http://127.0.0.1:7777/auth/linear

needsecret: The connector's config refers to secret:missing_one, but no such secret is stored.
  Store the secret, or fix the reference in the connector's config.
```

Your agent gets the same advice. A connector that isn't `ready` is listed with
its state in search results, so the agent can tell you why its tools are
missing and how to fix it. [Search and the two tools](./search) shows where.

When you fix a connector, by signing in or setting a missing secret, the daemon
reconnects it at once. This is **recovery**: the daemon waits for the
connector's first sync, so the command that made the fix reports it with its
tools.

What to do about each state is in
[Connector states](../guide/troubleshooting#connector-states). The output of
[`wayfindr status`](../reference/cli#wayfindr-status), column by column, is in
its reference entry.

## Warnings

A token that can't be refreshed runs out on Friday afternoon. You find out when
a call fails halfway through a task.

A **warning** is advice about a failure that hasn't happened yet: a connector
that will break unless you act. A token that can't be refreshed is about to
expire. A refresh token, or the OAuth client Wayfindr registered, is about to
end. A client certificate is about to expire. A connector hasn't been `ready`
for more than a day.

[`wayfindr status`](../reference/cli#wayfindr-status) lists every warning, with
what to do before it breaks:

```text
Warnings:
  linear: The access token expires at 2026-11-08T17:00:00Z and cannot be refreshed.
    Authorize again before then to avoid an interruption.
    http://127.0.0.1:7777/auth/linear
  jira: The connector has not been ready since 2026-11-05T10:00:00Z.
    Check that the server is running at the connector's url. Wayfindr reconnects on the next call.
```

The daemon logs each warning once, when it starts to apply. Your agent gets the
warnings of its `ready` connectors that are due within a day, in search results.
A token that can't be refreshed but has more than a day left shows as a
**note** instead.

Warnings only read. They never refresh a token or sign you in. Every warning
code is in [Warnings](../reference/cli#warnings), and what to do about each is in
[Troubleshooting](../guide/troubleshooting#warnings).

Next, [Search and the two tools](./search) covers how an agent finds a tool
among every connector's tools.
