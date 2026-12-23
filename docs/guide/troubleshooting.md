# Troubleshooting

Find your symptom in the table below, or start with [`wayfindr status`](../reference/cli#wayfindr-status). It asks
the running daemon about every connector and says what to do about each one that
needs attention:

```text
$ wayfindr status
CONNECTOR  STATE        TOOLS  LAST SYNC
broken     unreachable  0      never
fake       ready        1      2026-11-07T06:28:51Z
github     auth_error   0      never

broken: The connector's command could not be started.
  Check command in the connector's config: it must exist and be executable on the daemon's PATH.

github: The connector's config refers to secret:x, but no such secret is stored.
  Store the secret, or fix the reference in the connector's config.
```

Your agent gets the same text in the `unavailable` list of every [`search_tools`](../reference/meta-tools#search-tools)
result. [`wayfindr status`](../reference/cli#wayfindr-status) in the CLI reference
explains every column and section.

## Debugging toolkit

| Command                             | Shows                                                                       |
| ----------------------------------- | --------------------------------------------------------------------------- |
| [`wayfindr status`](../reference/cli#wayfindr-status)                   | Each connector's state and fix, warnings, and a config the daemon rejected. |
| [`wayfindr logs -n 50`](../reference/cli#wayfindr-logs)               | The daemon's last log lines, with the full reason for each state change.    |
| [`wayfindr calls --errors`](../reference/cli#wayfindr-calls)           | The agents' calls that didn't succeed, and why.                             |
| [`wayfindr search <words> --explain`](../reference/cli#wayfindr-search) | What an agent's search returns, and why each tool ranks where it does.      |
| [`wayfindr scope [connector]`](../reference/cli#wayfindr-scope)        | What agents get in this directory, with every limit applied.                |

[Monitoring](./monitoring) shows each one with an example.

## Find your symptom

| Symptom                                                                                                             | See                                                                                  |
| ------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------ |
| ``run `wayfindr init` first``, master key permissions, a newer database schema, or an unsupported Postgres database | [First-run failures](#first-run-failures)                                            |
| `daemon is not running`, or the daemon won't start                                                                  | [The daemon is not running](#the-daemon-is-not-running)                              |
| `daemon already running`, or the port is in use                                                                     | ["daemon already running"](#daemon-already-running)                                  |
| `The running daemon is v…, not this command's v…`                                                                   | [The running daemon is another version](#the-running-daemon-is-another-version)      |
| You changed [`server.listen`](../reference/configuration#listen) and nothing finds the daemon                                                            | [`server.listen` changed](#server-listen-changed-under-a-running-daemon)             |
| The client shows Wayfindr as failed, or can't find `wayfindr`                                                       | [The client can't find `wayfindr`](#the-client-can-t-find-wayfindr)                  |
| `401 unauthorized`, or an HTTP client asks you to sign in to Wayfindr                                               | [401 unauthorized](#_401-unauthorized)                                               |
| `403 forbidden origin`                                                                                              | [403 forbidden origin](#_403-forbidden-origin)                                       |
| The agent never calls [`search_tools`](../reference/meta-tools#search-tools)                                                                                | [The agent ignores Wayfindr's tools](#the-agent-ignores-wayfindr-s-tools)            |
| A connector isn't `ready`                                                                                           | [Connector states](#connector-states)                                                |
| `Warnings:` in [`wayfindr status`](../reference/cli#wayfindr-status)                                                                                    | [Warnings](#warnings)                                                                |
| `refers to secret:…` or `refers to env:…`                                                                           | [A missing secret](#a-missing-secret) or [variable](#a-missing-environment-variable) |
| A stdio connector works in your shell but not as a service                                                          | [A service doesn't see your environment](#a-service-doesn-t-see-your-environment)    |
| An OAuth or TLS error in [`wayfindr status`](../reference/cli#wayfindr-status) or [`wayfindr auth login`](../reference/cli#wayfindr-auth-login)                                                 | [Troubleshooting OAuth and TLS](./troubleshooting-oauth)                             |
| `redirect_uri_mismatch`, or a Google connector asking you to sign in again                                          | [Troubleshooting OAuth and TLS](./troubleshooting-oauth)                             |
| A tool is missing from search, or the agent picks the wrong one                                                     | [Tools and search](#tools-and-search)                                                |
| `The call outlasted the connector's timeout.`                                                                       | [A call times out](#a-call-times-out)                                                |
| `returned more than 16 MiB in one message`, or `response_too_large` in [`wayfindr status`](../reference/cli#wayfindr-status)                            | [An answer is too large](#an-answer-is-too-large)                                    |
| The agent says a tool call failed                                                                                   | [The agent says a tool call failed](#the-agent-says-a-tool-call-failed)              |
| `is hidden by …`, or `asks for the Wayfindr profile …`                                                              | [Scopes, profiles, and tokens](#scopes-profiles-and-tokens)                          |
| `needs the owner's approval before it runs`, or `2 approvals waiting` in [`wayfindr status`](../reference/cli#wayfindr-status)                          | [A call waits for your approval](#a-call-waits-for-your-approval)                    |
| `The owner denied … with these arguments`, or `approval … has expired`                                              | [A call waits for your approval](#a-call-waits-for-your-approval)                    |
| `… already has 8 open approvals (waiting, approved, or denied)`                                                                       | [A call waits for your approval](#a-call-waits-for-your-approval)                    |
| `needs your input, but your client …`                                                                               | [Questions from tools](#questions-from-tools)                                        |

## First-run failures

These stop [`wayfindr start`](../reference/cli#wayfindr-start), the shim, or a CLI command before anything is
connected. Each error names the cause:

| Error                                                                           | Cause and fix                                                                                                                                                                                                                                                                                                                                       |
| ------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| ``…: no such file or directory: run `wayfindr init` first``                     | There is no config, client token, or master key yet. Run [`wayfindr init`](../reference/cli#wayfindr-init); see the [quick start](../quick-start/local-agent). The shim words it ``client token: …: run `wayfindr init` first``. If you did run it, check that the daemon, the CLI, and the shim resolve the same paths; see [Paths and environment](../reference/paths-and-environment#precedence). |
| `master key: master key file permissions are too open: … run: chmod 600 <path>` | `<data>/master.key` is readable by group or others. Run the `chmod 600` it names. See [Master key](../reference/paths-and-environment#master-key).                                                                                                                                                                                                    |
| `open store: …: database schema is newer than this binary`                      | An older binary found a store a newer one migrated. Upgrade the binary again. See [Upgrades and downgrades](./storage#upgrades-and-downgrades).                                                                                                                                                                                                     |
| `open store: open postgres store: unsupported postgres database: …`             | The Postgres database isn't UTF8, or the server lacks ICU. The message says which. See [Postgres](./storage#postgres).                                                                                                                                                                                                                              |

## Daemon and startup

### The daemon is not running

```text
Error: daemon is not running on 127.0.0.1:7777: start it with `wayfindr start`, or run it as a service with `wayfindr service install`
```

Start it either way. See [Running the daemon](./running). Clients that use
[`wayfindr stdio`](../reference/cli#wayfindr-stdio) start it for you.

If [`wayfindr start`](../reference/cli#wayfindr-start) or the shim couldn't start it, you see (in your client's MCP
log, for the shim) one of:

```text
the daemon exited before it answered http://127.0.0.1:7777/healthz; see <data>/wayfindr.log
the daemon did not answer http://127.0.0.1:7777/healthz within 5s; see <data>/wayfindr.log
```

Run [`wayfindr logs -n 20`](../reference/cli#wayfindr-logs) to see why. The usual reasons are a config error, a
missing [`wayfindr init`](../reference/cli#wayfindr-init), and a store that can't be opened; see
[First-run failures](#first-run-failures).

### "daemon already running"

```text
Error: daemon already running at 127.0.0.1:7777 (pid 98736): it holds /Users/you/.local/share/wayfindr/daemon.lock
```

Another daemon already uses this data directory, and there can be only one. Use
the running one, or stop it first with [`wayfindr stop`](../reference/cli#wayfindr-stop). If you meant to run a
second, separate Wayfindr, give it its own data directory, config file, and
[`server.listen`](../reference/configuration#listen), with `--data-dir` and `--config` or [`WAYFINDR_DATA_DIR`](../reference/paths-and-environment#environment-variables) and
[`WAYFINDR_CONFIG`](../reference/paths-and-environment#environment-variables). [`wayfindr config path`](../reference/cli#wayfindr-config-path) shows which ones a command uses. See
[One daemon per data directory](./running#one-daemon-per-data-directory).

`127.0.0.1:7777 is in use: daemon already running?` means some other program
holds the port. Stop it or change [`server.listen`](../reference/configuration#listen).

### "does not hold the daemon lock"

```text
Error: something answers on 127.0.0.1:7777 but does not hold the daemon lock /Users/you/.local/share/wayfindr/daemon.lock: it is another program, or a daemon started with another data directory; stop it or change server.listen
```

Something answers on your [`server.listen`](../reference/configuration#listen), but it is not the daemon for your
data directory, so the CLI and the stdio shim send it nothing: not the client
token, and not a secret's value. It may be another program, a Wayfindr daemon
started with another `--data-dir`, or, on a shared machine, another user's
process. Find what holds the port (`lsof -i :7777` on macOS and Linux), stop it,
or give Wayfindr another [`server.listen`](../reference/configuration#listen).

### The running daemon is another version

After you upgrade or rebuild Wayfindr, a command may fail with:

```text
Error: the daemon could not load the new config and keeps running its last good one:
  load config …/wayfindr.toml: invalid config: connectors.gmail.auth.authorize_params: unknown key
The running daemon is v0.4.0, not this command's v0.5.0. Restart it with `wayfindr stop`, then `wayfindr start`; gmail is saved in the config file and loads then.
```

The command knows a key that the old daemon doesn't. Nothing needs redoing: the
connector is already in the config file, and the new daemon loads it when it
starts. A daemon run as a service starts again at the next login, or with
[`wayfindr service install`](../reference/cli#wayfindr-service-install).

### `server.listen` changed under a running daemon

The daemon applies [`server.listen`](../reference/configuration#listen) only when it starts. After you edit it,
[`wayfindr status`](../reference/cli#wayfindr-status) finds nothing at the new address, and the shim says
`daemon already running at …, but server.listen is now …: restart the daemon to
apply it`. Restart the daemon, then your stdio clients. See
[Changing the listen address](./running#changing-the-listen-address) for the
steps and for what else names the old address.

### A service doesn't see your environment

A daemon run by [`wayfindr service install`](../reference/cli#wayfindr-service-install) gets only the variables copied when
you installed it; see
[What the login service sees](../reference/paths-and-environment#what-the-login-service-sees).
This shows up two ways:

- A connector that reads [`${env:…}`](../reference/configuration#templates) goes to `auth_error`; see
  [A missing environment variable](#a-missing-environment-variable). Switch it
  to [`${secret:…}`](../reference/configuration#templates).
- A stdio connector goes to `unreachable` with
  `The connector's command could not be started.` because its command, such as
  `npx`, isn't on the `PATH` the unit saved. Run [`wayfindr service install`](../reference/cli#wayfindr-service-install)
  again from a shell where `which npx` works, or give [`command`](../reference/configuration#command) an absolute
  path.

The same applies to a daemon the shim started: it has your client's environment,
which may differ from your shell's.

## The client can't connect

### The client can't find `wayfindr`

The client lists Wayfindr as failed or disconnected, and its MCP log says the
command was not found (`ENOENT`, `command not found`, or similar). Clients run
[`wayfindr stdio`](../reference/cli#wayfindr-stdio) with their own `PATH`, which may not include the directory you
installed to, especially desktop apps started from the Dock or a launcher.

Give the client the absolute path instead, such as
`/Users/you/.local/bin/wayfindr`, as the command of its Wayfindr entry.
`which wayfindr` prints it. See
[Put it on your PATH](./installation#put-it-on-your-path).

### 401 unauthorized

The daemon answers `401 unauthorized` when a request to [`/mcp`](../reference/http#mcp) has no client
token, an empty one, or one that doesn't match. Some clients report it as an
OAuth or sign-in failure, since a 401 is how an MCP server asks for OAuth.

- **Over HTTP**, the client sends [`WAYFINDR_CLIENT_TOKEN`](../reference/paths-and-environment#client-token) from its own
  environment. Gemini CLI sends an empty token when the variable is unset. A
  desktop app started from the Dock doesn't see variables from your shell
  profile. Set it where the client starts, as in
  [Setting up HTTP](./clients#setting-up-http), or use the stdio shim, which
  reads the token itself.
- **After a rotation**, a client still holds the old value. Export the new one
  and restart the client. See
  [Rotating the client token](./running#rotating-the-client-token).
- **A scoped client token** stops working the moment you revoke it with
  [`wayfindr token revoke`](../reference/cli#wayfindr-token-revoke). Create a new one.
- **Through the shim**, a stale [`WAYFINDR_CLIENT_TOKEN`](../reference/paths-and-environment#client-token) in the client's
  environment wins over the token file. Unset it there.

To test a token, send the `initialize` request in [`/mcp`](../reference/http#mcp)
with `curl`: a `200` means the token works.

### 403 forbidden origin

The daemon refuses a request whose `Origin` header is present and not loopback
with `403 forbidden origin`. This keeps web pages in your browser away from the
daemon. A web-based client, or a client that sends a non-loopback `Origin`,
can't connect over HTTP; use a local client, or the stdio shim.

On an [auth link](./authentication#the-auth-link), the **Continue** button gets
the same `403` when the browser sends no `Origin` with the form, which some
privacy extensions strip. Allow it for `127.0.0.1`, or run
[`wayfindr auth login <connector>`](../reference/cli#wayfindr-auth-login) instead. See
[Host and Origin checks](../reference/http#host-and-origin-checks).

### The agent ignores Wayfindr's tools

The agent answers without calling [`search_tools`](../reference/meta-tools#search-tools), or says it has no tool for the
job.

1. Check that the client is connected and lists exactly two Wayfindr tools,
   [`search_tools`](../reference/meta-tools#search-tools) and [`call_tool`](../reference/meta-tools#call-tool). In Claude Code, run [`/mcp`](../reference/http#mcp).
2. Check that the tool is in reach: [`wayfindr search <words>`](../reference/cli#wayfindr-search) returns what the
   agent's search would.
3. Name the tools in your prompt, such as "use wayfindr's search_tools to find a
   Linear tool", or add a line to the project's agent instructions (`CLAUDE.md`,
   `AGENTS.md`): "To reach outside services, find a tool with wayfindr's
   search_tools, then run it with call_tool."

If the client still runs the same servers directly, the agent may pick those
instead. See
[Remove the servers from the client](./connectors#remove-the-servers-from-the-client).

## Connector states

### Connector states

What each state means is in
[Connector states](../learn/connectors#connector-states). This is how each one
is fixed:

| State         | How it's fixed                                                                                                                                                                                                                                                                                                                                                         |
| ------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `starting`    | Resolves on its own. Its advice reads "The connector is still connecting."                                                                                                                                                                                                                                                                                             |
| `needs_auth`  | Run [`wayfindr auth login <connector>`](../reference/cli#wayfindr-auth-login), or open the auth link. The daemon reconnects it as soon as the token is stored.                                                                                                                                                                                                                                                  |
| `auth_error`  | The summary names the cause: a missing [`${secret:…}`](../reference/configuration#templates) or [`${env:…}`](../reference/configuration#templates) value, a refused unattended grant, an unsupported client authentication method, a signing key or client certificate that can't be used, an untrusted TLS certificate, or a rejected DPoP proof. Change the config, or set the missing value. The daemon reconnects it as soon as you do. After fixing a refused grant at the provider, run [`wayfindr auth logout <connector>`](../reference/cli#wayfindr-auth-logout). |
| `unreachable` | Fix what the summary names: the command, the [`url`](../reference/configuration#url), or the server. Wayfindr retries on the next call to one of its tools, and HTTP connectors on every poll.                                                                                                                                                                                                         |

An `unreachable` connector that never connected has no tools in the catalog, so
nothing calls it. Fix its [`url`](../reference/configuration#url) with
[`wayfindr connector edit`](./connectors#fixing-a-connector), or its [`command`](../reference/configuration#command)
in the config; the change reconnects it at once.

For `needs_auth` and `auth_error` caused by OAuth or TLS, see
[Troubleshooting OAuth and TLS](./troubleshooting-oauth).

### Warnings

[Warnings](../reference/cli#warnings) lists each warning code and when it
applies. This is how each one is fixed:

| Code                    | What to do                                                                                                                                                                                                                                      |
| ----------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `no_refresh`            | Authorize again before then ([`wayfindr auth login <connector>`](../reference/cli#wayfindr-auth-login) or the auth link). The provider issued no refresh token. For Google, see [Google asks you to sign in every hour](./troubleshooting-oauth#google-asks-you-to-sign-in-every-hour). |
| `refresh_expiring`      | Authorize again before then for a new refresh token.                                                                                                                                                                                            |
| `registration_expiring` | Run [`wayfindr auth logout <connector>`](../reference/cli#wayfindr-auth-logout), then authorize again. The revoke deletes the old client; the sign-in registers a new one.                                                                                                               |
| `certificate_expiring`  | Replace [`cert_file`](../reference/configuration#connectors-name-tls) and its key with a renewed certificate before then. Wayfindr presents it from the next connection, without a restart.                                                                                                       |
| `stuck`                 | Follow the connector's own advice in [Connector states](#connector-states-1). If you no longer use it, remove it with [`wayfindr connector remove`](../reference/cli#wayfindr-connector-remove).                                                                                             |

What a warning is, and why it comes early, is in
[Warnings](../learn/connectors#warnings).

### A missing secret

```text
github: The connector's config refers to secret:x, but no such secret is stored.
  Store the secret, or fix the reference in the connector's config.
```

Store it. The daemon reconnects every connector that was waiting for it and
prints how each one came out:

```text
$ wayfindr secret set x
Value for secret x:
Secret x set.
github is ready.
```

If the secret exists but can't be decrypted, the summary reads
`…but the stored secret cannot be decrypted, likely because the master key changed.`
Set it again with [`wayfindr secret set <name>`](../reference/cli#wayfindr-secret-set). See [Secrets](./secrets).

### A missing environment variable

```text
exa: The connector's config refers to env:EXA_API_KEY, but the daemon's environment does not set it.
  Set the variable in the daemon's environment and restart it, or fix the reference.
```

The daemon reads its environment once, when it starts. Setting the variable in
your shell doesn't change a daemon that is already running. Set it where the
daemon starts, then restart it. Or store the value as a secret and reference
[`${secret:name}`](../reference/configuration#templates), which needs no restart.

## Tools and search

### A tool is missing from search

- Check that its connector is `ready` and its `TOOLS` count looks right. A count
  such as `38 (4 hidden)` means the connector's
  [tools list](./access/tools-lists) hides some tools;
  [`wayfindr connector tools <connector>`](../reference/cli#wayfindr-connector-tools) shows which.
- Look at `LAST SYNC`. A tool the upstream added after it isn't in the catalog
  yet. [`refresh_interval`](../reference/configuration#refresh-interval) says
  when each connector syncs again.
- Search with the tool's own name: [`wayfindr search <name>`](../reference/cli#wayfindr-search). If that finds it,
  try other words, or turn on [embeddings](./embeddings).
- Run [`wayfindr scope`](../reference/cli#wayfindr-scope) where the agent works: a project scope or profile may
  hide it there.
- If `LAST SYNC` ends in `(failed)` with `response_too_large`, the server's
  tool list is longer than Wayfindr reads. See
  [An answer is too large](#an-answer-is-too-large).

To re-sync a connector now, restart the daemon. See
[The catalog](../learn/search#the-catalog).

### The agent picks the wrong tool

Run the agent's query yourself with `--explain`:

```sh
wayfindr search "open a ticket" --explain
```

- If the `Embeddings:` header says `failed (…)`, the provider is failing now,
  and agents' searches fall back to lexical results while it does. Fix the
  provider; the reason says what went wrong. Each header value is in
  [`wayfindr search`](../reference/cli#wayfindr-search). See
  [Embeddings](./embeddings).
- If the tool you wanted has `-` under LEXICAL, none of the query's words are in
  its name, title, or descriptions. Turn on [embeddings](./embeddings), or
  expect the agent to need other words.
- If it is on page 2, the agent may not have looked there. Check its connector
  is `ready`: tools of a connector under `Unavailable:` still rank, but calling
  them fails until you fix it.

See
[Why a tool ranks where it does](./monitoring#why-a-tool-ranks-where-it-does)
for how to read the columns.

### A call times out

```text
The call outlasted the connector's timeout.
To fix: Try again, or raise timeout in the connector's config if the tool is slow.
```

Each connector's [`timeout`](../reference/configuration#timeout) bounds one call, `2m` by default. [`wayfindr calls`](../reference/cli#wayfindr-calls)
shows these as `failed: timeout`. For a slow tool, raise it:

```sh
wayfindr connector edit slow-reports --timeout 10m
```

Your client may also limit how long a tool call can take; check its MCP settings
if calls stop sooner. See [Timeouts](./connectors#timeouts).

### An answer is too large

```text
linear returned more than 16 MiB in one message.
To fix: Call it with narrower arguments or pagination. There is no setting that raises this limit.
```

Wayfindr reads at most 16 MiB of one message from an upstream: an HTTP response,
or one line of a stdio server's output. A larger one fails the call, and
[`wayfindr calls`](../reference/cli#wayfindr-calls) shows it as `failed: body` (HTTP) or `failed: message` (stdio).
Wayfindr closes the connection, so the next call reconnects. The connector stays
`ready`. Ask for less: most tools that can return that much take a filter, a
limit, or a page.

An event of a streamed answer has the same limit. A larger one breaks the
stream, so the call fails as `unreachable`, and the next call reconnects.

A tool list has limits too: 50 pages, 2,000 tools, and 32 MiB of tool
definitions, and a page cursor may not repeat. A sync past them fails with
`response_too_large (sync_pages)`, `(sync_tools)`, or `(sync_bytes)` under
`Last sync failed:` in [`wayfindr status`](../reference/cli#wayfindr-status), and the catalog keeps the tools from
the last sync that worked. The server is serving more tools
than an agent can use, or its paging is broken; if it has a setting for which
tools it serves, narrow them.

### The agent says a tool call failed

List the calls that didn't succeed:

```sh
wayfindr calls --errors
```

RESULT says how each call ended, and the reason after the colon says why:

| RESULT                                                                                           | What happened                                                                                                                     | Fix                                                                                                    |
| ------------------------------------------------------------------------------------------------ | --------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------ |
| `tool_error`                                                                                     | The upstream ran the tool and returned its own error.                                                                             | Read the error text under the call's row in [`wayfindr calls`](../reference/cli#wayfindr-calls), cut to 500 bytes. The full result is in the agent's transcript, or, with capture on for the tool's class, in [`wayfindr calls show <id>`](../reference/cli#wayfindr-calls-show). |
| `rejected: …`                                                                                    | Wayfindr refused the call without calling the upstream: an unknown tool, arguments that don't match its schema, or a hidden tool. | See [Scopes, profiles, and tokens](#scopes-profiles-and-tokens).                                       |
| `rejected: pending`, `denied`, `expired`, `queue_full`, `ambiguous`, or `too_large`              | A call from a remote client token or OAuth grant needs your approval, and doesn't have it.                                        | Run [`wayfindr approvals`](../reference/cli#wayfindr-approvals); see [A call waits for your approval](#a-call-waits-for-your-approval).        |
| `failed: timeout`                                                                                | The call outlasted the connector's timeout.                                                                                       | See [A call times out](#a-call-times-out).                                                             |
| `failed: body` or `message`                                                                      | The upstream answered with more than 16 MiB in one message.                                                                       | See [An answer is too large](#an-answer-is-too-large).                                                 |
| `failed: unreachable`, `connect_refused`, `connect_timeout`, `spawn_failed`, or `auth_server`    | Wayfindr couldn't reach the upstream or start its command.                                                                        | Run [`wayfindr status`](../reference/cli#wayfindr-status); see [Connector states](#connector-states).                                      |
| `failed: needs_auth`, `no_credential`, `refresh_failed`, `token_revoked`, or another auth reason | The connector has no usable credential, or its auth setup is wrong.                                                               | Run [`wayfindr status`](../reference/cli#wayfindr-status); see [OAuth errors](./troubleshooting-oauth#oauth-errors).                       |
| `failed: secret` or `failed: env`                                                                | The connector's config refers to a secret or variable that isn't set.                                                             | See [A missing secret](#a-missing-secret) or [variable](#a-missing-environment-variable).              |
| `failed: rejected`                                                                               | The upstream refused the call with a protocol error, such as bad arguments. Not the same as the `rejected` result.                | Read the error in the agent's transcript.                                                              |
| `failed: no_client`, `client_too_old`, `no_elicitation`, `sampling`, or `concurrent_calls`       | The tool asked a question that couldn't reach you.                                                                                | See [Questions from tools](#questions-from-tools).                                                     |
| `failed: canceled`                                                                               | The client gave up before the call finished, or the daemon stopped while it ran.                                                  | Check your client's tool-call timeout.                                                                 |
| `failed: catalog`, `upstream`, or `internal`                                                     | Wayfindr itself failed.                                                                                                           | Run [`wayfindr logs`](../reference/cli#wayfindr-logs).                                                                                   |

[`wayfindr calls`](../reference/cli#wayfindr-calls) lists every result.

## Scopes, profiles, and tokens

[Control what agents can use](./access/#what-agents-see) lists each refusal, the
layer behind it, and how [`wayfindr calls`](../reference/cli#wayfindr-calls) shows it.

### "is hidden by the tools list"

The connector's [tools list](./access/tools-lists) hides the tool the agent
called. If the agent should use it, add its name to the list; the daemon applies
the change when you save. [`wayfindr connector tools <connector>`](../reference/cli#wayfindr-connector-tools) shows every
tool and whether the list exposes it.

### "is hidden by this project's Wayfindr scope"

A [project scope](./access/project-scopes), the `.wayfindr.toml` in the project
or a parent directory, hides the tool or its connector. Run [`wayfindr scope`](../reference/cli#wayfindr-scope) in
the project to see which file applies and what it allows, and
[`wayfindr scope <connector>`](../reference/cli#wayfindr-scope) for one connector's tools. To let agents use the
tool there, add it to the file, then reconnect your client to Wayfindr.

### "is hidden by the Wayfindr profile"

The [profile](./access/profiles) the client names, with
[`wayfindr stdio --profile`](../reference/cli#wayfindr-stdio) or [`?profile=`](../reference/http#mcp) on its URL, hides the tool or its
connector. Run [`wayfindr scope --profile <name>`](../reference/cli#wayfindr-scope) to see what the profile allows,
and [`wayfindr scope <connector> --profile <name>`](../reference/cli#wayfindr-scope) for one connector's tools. To
let agents use the tool, allow it in [`[profiles.<name>]`](../reference/configuration#profiles-name) in your config. The
daemon applies the change when you save; the client doesn't need to reconnect.

### "asks for the Wayfindr profile"

The client names a profile your config doesn't have, so Wayfindr refuses every
request from it rather than give it everything. The name may be misspelled in
the client's config, or the profile may be missing from yours, for example after
you cloned a project whose committed `.mcp.json` names a teammate's profile.
[`wayfindr scope --profile <name>`](../reference/cli#wayfindr-scope) lists the profiles your config defines. Fix
the name in the client's config, or add the profile to yours.

If the daemon couldn't load your last edit, it is still running the config from
before it, which may not have the profile yet. [`wayfindr status`](../reference/cli#wayfindr-status) shows the error
under **Config error**. A profile that names a connector your config doesn't
have is one such error.

A client that names its profile twice, such as `--profile` and [`?profile=`](../reference/http#mcp)
together, or with a name that isn't valid, is refused the same way with
`names its Wayfindr profile more than once, or with a name that isn't valid`.
Name it once. A name is lowercase letters, digits, `_`, and `-`, starts with a
letter or digit, and is at most 63 characters. On an HTTP client, check the
whole URL: a query Wayfindr can't read, such as one with a `;` or a stray `%`,
or the key spelled `Profile`, is refused the same way, since Wayfindr can't tell
which profile it meant.

### Wayfindr fails to start in one project

If your client shows Wayfindr as failed only in some projects, one of two
things is wrong in that project:

- An invalid `.wayfindr.toml` makes [`wayfindr stdio`](../reference/cli#wayfindr-stdio) refuse to start, rather
  than run without the limits the file asks for. Run [`wayfindr scope`](../reference/cli#wayfindr-scope) in the
  project; it prints the same error, with the key that's wrong.
- The project's client config, such as a committed `.mcp.json`, names a profile
  your config doesn't have. See
  ["asks for the Wayfindr profile"](#asks-for-the-wayfindr-profile).

### "no connector is called …" with a scoped token

```text
There is no tool called gmail.send: no connector is called gmail.
```

A client with a [scoped client token](./access/scoped-tokens) sees only the
token's connectors; any other is as if it weren't configured.
[`wayfindr token list`](../reference/cli#wayfindr-token-list) shows each token's connectors. A token's connectors can't
be changed: revoke it and create another.

### "This client token cannot use the admin API"

A CLI command found a scoped client token in [`WAYFINDR_CLIENT_TOKEN`](../reference/paths-and-environment#client-token). Only the
default client token can use the commands that talk to the daemon. Unset the
variable, or run the command where the default token applies.

### A call waits for your approval

A remote client token or OAuth grant made with
[approval entries](./access/scoped-tokens#approval-gates) has some calls held
until you approve them. The agent's call is refused, [`wayfindr calls`](../reference/cli#wayfindr-calls) shows it
as `rejected` with the reason after the colon, and [`wayfindr status`](../reference/cli#wayfindr-status) ends with
`N approvals waiting` while any is unanswered. List them, with each call's full
arguments:

```sh
wayfindr approvals
```

| The agent sees                                                                                              | [`wayfindr calls`](../reference/cli#wayfindr-calls) | What happened and what to do                                                                                                                                                       |
| ----------------------------------------------------------------------------------------------------------- | ---------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `slack.post_message needs the owner's approval before it runs (approval a3f2).`                             | `rejected: pending` | The call waits for you. Run [`wayfindr approvals approve a3f2`](../reference/cli#wayfindr-approvals-approve), which shows the call and asks before it approves it (or use the console's Approvals page). The agent has to call again with the same arguments. |
| `The owner denied slack.post_message with these arguments (approval a3f2).`                                 | `rejected: denied`  | You denied it, and a denial stands until the entry expires. You can still approve it, then the agent calls again. A call with other arguments needs its own approval. |
| `The owner's approval of slack.post_message with these arguments (approval a3f2) has expired.`              | `rejected: expired` | The entry outlived its [lifetime](./access/scoped-tokens#approval-gates). The agent calls again with the same arguments, which waits for you again. An expired entry may instead read as no entry, and the call waits again. |
| `slack.post_message needs the owner's approval before it runs, but this client already has 8 open approvals (waiting, approved, or denied), so Wayfindr refused it.` | `rejected: queue_full` | The client's queue is full, and nothing is dropped to make room. Answering doesn't free a place: it frees when an approved call is retried with the same arguments, or when an entry expires. Approve the waiting ones and let the agent retry them. An agent that changes its arguments on every try fills the queue; tell it to retry with the same arguments. |
| `slack.post_message needs the owner's approval, and its arguments repeat a key in an object or hold text that isn't valid UTF-8, …` | `rejected: ambiguous` | Wayfindr can't hold a call whose arguments read two ways. The agent has to send each key once (keys that differ only in case or Unicode form, such as `ﬁle` and `file`, count as the same key) and only valid UTF-8. |
| `slack.post_message needs the owner's approval, and its arguments are larger than 64 KiB or nest deeper than 32 levels, …` | `rejected: too_large` | Wayfindr holds only arguments you can read in full. The agent has to send smaller, flatter arguments, for example over several calls. |

[`wayfindr call --token-file <file>`](../reference/cli#wayfindr-call) runs a call as that token and, for a call
that waits, prints `To approve it: wayfindr approvals approve <id>`.

Some things that look like a missed approval:

- **The approval didn't run anything.** It lets the agent's *next* call run. The
  agent has to make the same call again, with the same arguments, before the
  approval expires.
- **The approved call waits again.** It was used already (an approval is used
  up before the upstream is called, even if the call then fails), or the daemon
  restarted, which drops every entry: waiting, approved, and denied. Approve the
  new one. A gated call that was answering a question from its server when the
  daemon restarted starts again too.
- **[`wayfindr approvals approve <id>`](../reference/cli#wayfindr-approvals-approve) says no approval is waiting.** The id
  expired, was used, or never existed. Run [`wayfindr approvals`](../reference/cli#wayfindr-approvals) for the current
  ids.
- **[`wayfindr approvals approve <id>`](../reference/cli#wayfindr-approvals-approve) says `not a terminal`.** It asks before it
  approves, and couldn't ask. Read the call it printed, or run
  [`wayfindr approvals`](../reference/cli#wayfindr-approvals), then run it again with `--yes`.
- **Nothing is held that you expected to be.** An entry holds one class only:
  `@write` doesn't hold `destructive` tools or tools the upstream gave no
  annotations. See [Approval gates](./access/scoped-tokens#approval-gates).

## Questions from tools

Some tools ask you something during a call; see
[Elicitation](../learn/credentials#elicitation). When the question can't reach
you, the call fails with one of these, and the tool is told you cancelled. The
first three reach a client connected over HTTP. The fourth comes from the shim.
The rest can reach any client.

| Error                                                                                                                            | Fix                                                                                                                                                  |
| -------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------- |
| `linear.create_issue needs your input, but your client's MCP version (2025-11-25) can't ask you.`                                | Over HTTP, only MCP 2026-07-28 clients can be asked. Update the client, or connect it with [`wayfindr stdio`](../reference/cli#wayfindr-stdio), which can ask clients of every version. |
| `linear.create_issue needs your input, but your client does not support elicitation.`                                            | Use a client that supports elicitation, or connect it with [`wayfindr stdio`](../reference/cli#wayfindr-stdio).                                                                         |
| `linear.create_issue needs your input, but your client can't ask you.`                                                           | Connect the client with [`wayfindr stdio`](../reference/cli#wayfindr-stdio).                                                                                                            |
| `This tool needs your input, but your client could not be asked (…).`                                                            | The shim, [`wayfindr stdio`](../reference/cli#wayfindr-stdio), couldn't show the question: the client declares no elicitation, or not the kind the question needs. Use a client that supports elicitation. |
| `The answer arrived too late or does not belong to this call.`                                                                   | The answer window passed, or the answer came back to the wrong call. Call the tool again.                                                            |
| `The upstream asked for input while another call to it was running, so Wayfindr could not tell which call the question was for.` | An older upstream asked during parallel calls. Call the tool again once the connector's other calls have finished.                                   |
| `This tool asks the client to sample a message with its model, which Wayfindr does not support.`                                 | Use another tool, or run this one in a client connected to the upstream directly.                                                                    |

[Questions from upstreams](../reference/compatibility#questions-from-upstreams-elicitation)
lists which clients can be asked and how long an answer can take, and the
[meta-tools reference](../reference/meta-tools#call-tool-errors-when-the-upstream-asks-a-question)
has the exact results.
