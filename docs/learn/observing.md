# Seeing what happens

Wayfindr keeps a record of every tool call its agents make, and of what changes
around them. It sends numbers off your machine only when you turn that on, and
only where you say.

## The call log

An agent worked through the night with a scoped client token. In the morning
you want to know what it called, whether anything failed, and whether it made
the same call twice. The agent's own transcript is on a vendor's server, or
gone.

The **call log** is the daemon's record of every
[`call_tool`](../reference/meta-tools#call-tool) call. It records that a call
happened, what it resolved to, and how it ended:

- when it arrived, and how long the upstream took;
- the client, and the client token it used;
- the tool, as the agent named it, and the class of the tool it resolved to;
- a hash of the definition the tool had when the call arrived
  ([below](#the-history-of-a-tool-s-definition));
- the result, and the size of what the upstream returned;
- the size of the arguments, and a fingerprint of the arguments and of the
  result, which shows when the same call was made again;
- the rounds of one call that asked for input, linked as a chain.

By default the log keeps no call's arguments and no upstream result. What an
agent sent or read stays out of it, and only the sizes and fingerprints remain.
A call that didn't end `ok` also keeps the error text the agent got back.

To read back what a call sent and what came back, turn on **capture** for a
tool class:

```toml
[calls]
capture = ["@write", "@destructive"]
```

From then on, a call to a tool of that class keeps its arguments and its
result too, sealed with the master key and bound to its own row. Each is kept
up to 64 KiB and for 7 days by default
([`[calls]`](../reference/configuration#calls)). Only you can open it:
[`wayfindr calls show <id>`](../reference/cli#wayfindr-calls-show) prints it,
and the console shows it on the call's page. A process running as you can open
it too; [Captured payloads](../guide/security#captured-payloads) says where
that defense stops.

[`wayfindr calls`](../reference/cli#wayfindr-calls) reads it. With `--repeats`
it lists only the calls that were made more than once:

```sh
wayfindr calls --repeats
```

```text
ID                                    TIME                  CLIENT       TOKEN    TOOL                     CLASS  DURATION  RESULT      SIZE
0193f0c5-6b2e-7000-8000-000000000012  2026-11-08T09:14:02Z  claude-code  default  linear.create_issue ×3   write  412ms     ok          312 B
0193f0c5-6b2e-7000-8000-000000000011  2026-11-08T09:13:40Z  claude-code  default  linear.search_issues ×2  read   1.2s      tool_error  48 KiB
                                                                                                                            Unknown filter: state=opne
```

A `×N` beside a tool means N calls sent the same arguments, through the same
client token, to the same tool. The fingerprint that Wayfindr compares them by
can't be read back into the arguments. A match shows the call was made again.
It doesn't show that the tool did the same thing twice.

Two columns name who made the call, and they differ in trust. CLIENT is the
name the client says it has, so any client can claim any name. TOKEN is what the
daemon checked: `default`, or the name of a scoped client token
([Limiting what agents reach](./narrowing)). To see what one unattended
agent did, read its token.

The daemon deletes old calls after
[`[calls] retention`](../reference/configuration#retention), and that key can turn
the log off.

::: details Where the call log is kept
The call log lives in the **store**, with the catalog, your secrets, and your
OAuth tokens. The store is SQLite by default, a file in the data directory that
needs no setup. Postgres is the other choice, for a database you already run.
Each keeps the same data. A call log row's metadata is never encrypted, because
it holds no credentials; a captured payload is sealed with the master key, like
a secret. See [Storage](../guide/storage) and
[`[storage]`](../reference/configuration#storage).
:::

## The event log

A call to `linear.create_issue` was rejected for arguments that had matched
the tool that morning. The call log says what the agent sent. It doesn't say
what changed around the call: whether the tool's schema moved, who made the
client token the agent used, or which of your approvals let a call through.

The **event log** is the daemon's record of what changed around what agents can
do. Each change is one **event**: when it happened, its kind, the connector it
is about, what changed, and a detail that depends on the kind.

| Kinds                                     | What changed                                                                                                              | `detail`                                                  |
| ----------------------------------------- | ------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------- |
| `tool_added`, `tool_removed`              | A sync first listed a tool, or lost it: removed upstream, or hidden by the tools list.                                    | `class`                                                   |
| `tool_changed`                            | A sync stored another definition of the tool.                                                                             | `class`, `previous_class`, `changed`                      |
| `connector_added`, `connector_removed`    | The config gained or lost a connector. Renaming one is both.                                                              | none                                                      |
| `connector_changed`                       | A connector's settings changed.                                                                                           | `url_changed`                                             |
| `token_created`, `token_revoked`          | A scoped client token, a remote one, or an OAuth grant was created or revoked.                                            | `kind`, `connectors`, `created`                           |
| `secret_set`, `secret_deleted`            | A secret was stored or deleted.                                                                                           | none                                                      |
| `credential_stored`, `credential_revoked` | A connector's OAuth credential was stored by an auth flow, or revoked.                                                    | `grant`                                                   |
| `approval_granted`, `approval_denied`     | You approved or denied a call that waited for your approval.                                                              | `created`, `tool`, `client_token`, `argument_fingerprint` |

**What counts as a change.** A [sync](./search#the-catalog) compares each
tool's definition with the one it stored. A changed input schema, `required`
list, `outputSchema`, or annotations is a change, as a changed description is,
and `changed` names which of them differed: `title`, `description`,
`input_schema`, `required`, `annotations`, `output_schema`, or `other`, for a
field outside those. A tool that a
[tools list](./narrowing#tools-lists-and-tool-classes) hides is a removal;
shown again, it is an addition. A profile or a project scope hides per request
and changes no catalog, so it makes no event. A connector's first sync records
one `tool_added` for each tool that reaches the catalog.

**Where events come from.**

- **Tools:** each sync. One event for each tool the sync added, changed, or
  removed; a sync that changed nothing, or failed, records none. A sync that
  rebuilds a tool's embedding but stores the same definition records none for
  it: that is no change to what an agent is shown.
- **Connectors:** each time the daemon reloads its config. The connectors it
  starts with record none. A connector removed while the daemon was stopped
  records one `connector_removed` at the next start, when that start drops
  the catalog it left behind; a connector that had no tools leaves nothing
  to drop, and records none. Removing a connector is that one event, not one
  per tool.
- **Client tokens and OAuth grants:** [`wayfindr token create`](../reference/cli#wayfindr-token-create),
  [`wayfindr token revoke`](../reference/cli#wayfindr-token-revoke), and the
  console's Client tokens and Cloud agents pages.
- **Secrets:** [`wayfindr secret set`](../reference/cli#wayfindr-secret-set),
  [`wayfindr secret remove`](../reference/cli#wayfindr-secret-remove), and any
  other door that stores or deletes one:
  [`wayfindr connector add`](../reference/cli#wayfindr-connector-add),
  [`wayfindr connector remove`](../reference/cli#wayfindr-connector-remove),
  which deletes each secret the connector referenced that nothing left uses,
  and the console's add-connector form.
- **Credentials:** an auth flow that stores a connector's token records
  `credential_stored`. A revoke records `credential_revoked`, as
  [`wayfindr auth logout`](../reference/cli#wayfindr-auth-logout), the
  console's sign out, and
  [`wayfindr connector remove`](../reference/cli#wayfindr-connector-remove)
  make one. A token refresh is not a change and records none.
- **Approvals:** each time you approve or deny a waiting call, in the console
  or with [`wayfindr approvals`](../reference/cli#wayfindr-approvals). An
  answer that changes nothing, such as approving a call you already approved,
  records none.

**An event never holds a secret value, a token value, a credential, or an
argument.** An approval event carries a fingerprint of the call's arguments,
which is keyed and reveals nothing of them.

[`wayfindr events`](../reference/cli#wayfindr-events) reads the log, newest
first:

```sh
wayfindr events
```

Its output for one connector's morning, newest first:

```text
TIME                  KIND              CONNECTOR  SUBJECT       DETAIL
2026-12-23T17:10:51Z  tool removed      linear     create_issue  write; definition d16b4687b2b6
2026-12-23T17:10:38Z  tool changed      linear     create_issue  write; input_schema changed; definition aaef4dc62575 → d16b4687b2b6
2026-12-23T17:10:27Z  approval denied   linear     4550          tool linear.create_issue; token grok-bot@1798045813262; argument fingerprint f98e01bca776
2026-12-23T17:10:27Z  approval granted  linear     cfb4          tool linear.create_issue; token grok-bot@1798045813262; argument fingerprint baa7bb8a525f
2026-12-23T17:10:13Z  token created     -          grok-bot      remote; connectors linear; created 2026-12-23T17:10:13.262Z
2026-12-23T17:10:02Z  tool added        linear     create_issue  write; definition aaef4dc62575
```

Read it from the bottom up to follow the order things happened. Each row's
columns are:

- **TIME** is when the change happened, in UTC.
- **KIND** is what changed.
- **CONNECTOR** is the connector the change is about, and `-` for a change that
  is no connector's.
- **SUBJECT** is what changed: the tool's name, the connector's name, the
  client token's or OAuth grant's name, the secret's name, or the approval's
  id.
- **DETAIL** says what the kind has to add. A tool event gives the class of its
  definition and, for a change, the fields that differed, then the definition
  hash and, for a change, the one it replaced, an arrow, and the new one. Each
  hash shows as its first 12 characters.

**Joining an approval to its calls.** In the sample, `approval granted` has the
subject `cfb4`. The calls it held are the call log rows whose **Approval** is
`cfb4` and whose **Approval created** equals the event's `created`. The id
alone is not enough, because a daemon restart starts the ids over. The event's
`detail` narrows the search: `tool` is the tool, and `client_token` is the
client token's instance, its name before the `@`. List those calls, then read
each in full:

```sh
wayfindr calls --token grok-bot --tool linear.create_issue --since 7d
wayfindr calls show 01a2a3e2-0262-7416-849c-2ec91e7a405e
```

On each row **Approval** and **Approval created** match the event, and
**Argument fingerprint** is its `argument_fingerprint`. For a granted approval
they are each call that waited for it and the one call that then ran with it.
For a denied one, they are every call it refused, before and after you denied
it. With `--json` on both commands, the event's `detail.created` equals the
call's `approval_created`, and `detail.argument_fingerprint` equals its
`args_fp`.

Events are kept for [`[events] retention`](../reference/configuration#events),
90 days by default. The daemon deletes older ones when it starts and every
hour after. `"0s"` turns the event log off: nothing is recorded and nothing is
deleted, so the events already in the log stay, and
[`wayfindr events`](../reference/cli#wayfindr-events) then says the log is off.

The log is not a complete record. The daemon hands each event to a queue 1024
deep and returns at once, so a change never waits on the store. When the queue
is full it drops the event rather than slow a sync, and the daemon log says
how many ([`wayfindr logs`](../reference/cli#wayfindr-logs)). An event whose
detail is over 4 KiB is dropped the same way, and retention removes the rest.
The trail is on this machine, for you: a process running as you can change or
remove an event, and nothing shows it.

## The history of a tool's definition

A call to `linear.create_issue` went through this morning. Since then the tool
has asked for a `priority` argument, and the same call now fails on it. Did the
agent skip an argument the tool required, or did the tool change after the
call?

The call log answers it. A row records a **definition hash** when its call
resolved a tool: the SHA-256 of the tool's definition, as JSON, when the call
arrived. Wayfindr keeps every definition a connector serves as a **tool
version**, under that hash. So the hash on a row resolves to the definition the
call ran under, never to the tool's definition today.

[`wayfindr calls show <id>`](../reference/cli#wayfindr-calls-show) prints the
version after the hash. This is the morning's call, read after the tool
changed:

```text
$ wayfindr calls show 01a2a3e1-c9fe-7ec5-9397-a8f3794571fb
Definition hash:        aaef4dc62575a5d5879e30f923e0e66ec8f060d758896e4faf1460639ed7ec03
Definition class:       write
Definition name:        create_issue
Definition first seen:  2026-12-23T17:10:02Z
Definition last seen:   2026-12-23T17:10:02Z
Definition retired at:  2026-12-23T17:10:38Z
Definition:             {"annotations":{"destructiveHint":false,"idempotentHint":false,"readOnlyHint":false},"description":"Create a new issue in a team.\nChoose the team by its key.","inputSchema":{"properties":{"team":{"description":"The team's key.","type":"string"},"title":{"description":"The issue's title.","type":"string"}},"required":["team","title"],"type":"object"},"name":"create_issue","title":"Create an issue"}
```

The definition has two arguments, so the call was right by the definition it
ran under. **Definition retired at** says when that definition stopped being
the catalog's, and the [event log](#the-event-log) says what replaced it: the
`tool changed` event, with both hashes.

**What is kept.** A version holds the definition as the catalog stored it, the
tool's exact name, its class, when Wayfindr first and last saw it, and, once it
stops being the catalog's, when that was. Each sync moves a version's last
seen. A sync that lists another definition makes a new version and retires the
old one, and so does a tool that leaves the catalog, removed upstream or
hidden by a tools list. A definition that returns later is current again, and
so is its version.

| **Definition** reads                                                                                                                                       | When                                                                                          | Lines after **Definition hash**                                                                                                                           |
| ---------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------- |
| The definition's JSON                                                                                                                                      | A version holds the row's hash.                                                               | **Definition class**, **Definition name**, **Definition first seen**, **Definition last seen**, **Definition retired at** once it has one, then the JSON. |
| `The version this call ran under is no longer stored: it was replaced before definitions were kept.`                                                       | No version holds the hash, because that definition was replaced before definitions were kept. | That sentence, then `Its definition hash is <hash>.`                                                                                                      |
| `No definition is kept for this call: it was logged before definitions were kept, or it resolved no tool.`                                                 | The row has no hash: the call was logged before definitions were kept, or resolved no tool.   | That sentence alone.                                                                                                                                      |

**History begins when Wayfindr first kept versions.** Before it serves a call
or starts a sync, the daemon takes each stored tool's definition as that
tool's first version, in one transaction, and records no event for it. A
definition replaced before then is lost for good: a call that ran under it
reads as no longer stored. If that step fails, the daemon doesn't start.

**A version that a kept call or event names is never deleted.** The version the
catalog holds now is never deleted at all. A retired one is deleted once it
has been retired for [`[events] retention`](../reference/configuration#events)
and no call or event still in the logs names it, by connector and definition
hash (a change event's previous hash counts). So with
[`[calls] retention`](../reference/configuration#retention) set to `"0s"`, the
versions its calls name stay as long as the rows. And when
[`wayfindr calls show`](../reference/cli#wayfindr-calls-show) says a version
is no longer stored, the cause is one: it was replaced before definitions were
kept.

Keep `[events] retention](../reference/configuration#events)` well above the
length of a call. A call's row is written when the call ends, so a retention
shorter than a call could let the prune delete the version a running call
resolved to, before its row names it. The default of 90 days is far above any
call.

The call log answers "what happened?" and the event log answers "what
changed?", on this machine. To answer them with graphs and alerts, read
[What did agents call?](../guide/monitoring#what-did-agents-call) and
[Operator metrics](#operator-metrics).

## Operator metrics

The call log shows the calls of the last days. It doesn't graph a failure rate,
keep history past its retention, or page you when a connector needs you. You
already run a backend that does, such as Grafana or Prometheus.

**Operator metrics** are counts and timings about your own gateway that the
daemon pushes to an OpenTelemetry endpoint you name: calls, searches, connector
states, the catalog, and token refreshes. They are off until you turn them on
with [`[metrics]`](../reference/configuration#metrics):

```toml
[metrics]
enabled  = true
endpoint = "http://127.0.0.1:4318"
```

They are metadata only. They carry names you chose, such as connector and
client token names, and never a tool's arguments or results, error text, or a
credential. They go to your endpoint and nowhere else. A hosted backend sees the
names, so read
[what leaves your machine](../reference/metrics#what-leaves-your-machine) before
you point them at one.

To set up a backend and the questions worth asking it, follow
[Export metrics](../guide/monitoring#export-metrics).

## The usage report

The Wayfindr maintainers want to know which platforms and versions to keep
testing. You want nothing to leave your machine unless you said so. Operator
metrics don't help them: they go to you.

The **usage report** is a separate, opt-in report the daemon sends the
maintainers once a day. It holds counts and versions: your build and platform,
how many connectors of each kind you have, and how many searches and calls went
through. It never holds connector or tool names, URLs, arguments, or results.
It is also called telemetry.

It is off unless you turn it on. [`wayfindr init`](../reference/cli#wayfindr-init)
asks when it writes a new config on a terminal, and the answer defaults to
no. Turn it on later with
[`[telemetry]`](../reference/configuration#telemetry):

```toml
[telemetry]
enabled = true
```

The two reports differ in who reads them:

|                | Operator metrics                                    | Usage report                                            |
| -------------- | --------------------------------------------------- | ------------------------------------------------------- |
| Goes to        | Your endpoint                                       | The Wayfindr maintainers                                |
| Carries        | Your connector and token names                      | Counts, versions, platform                              |
| Turned on with | [`[metrics]`](../reference/configuration#metrics)     | [`[telemetry]`](../reference/configuration#telemetry)     |

Every field the report holds, and everything that keeps it off, is in
[Telemetry](../reference/telemetry).
