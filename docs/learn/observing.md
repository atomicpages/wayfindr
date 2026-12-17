# Seeing what happens

Wayfindr keeps a record of every tool call its agents make. It sends numbers
off your machine only when you turn that on, and only where you say.

## The call log

An agent worked through the night with a scoped client token. In the morning
you want to know what it called, and whether anything failed. The agent's own
transcript is on a vendor's server, or gone.

The **call log** is the daemon's record of every
[`call_tool`](../reference/meta-tools#call-tool) call. It records that a call
happened and how it ended:

- when it arrived, and how long the upstream took;
- the client, and the client token it used;
- the tool, as the agent named it;
- the result, and the size of what the upstream returned.

It never stores a call's arguments or the upstream's result. What an agent sent
or read stays out of it. A call that didn't end `ok` also keeps the error text
the agent got back.

[`wayfindr calls`](../reference/cli#wayfindr-calls) reads it:

```sh
wayfindr calls --since 7d --errors
```

```text
TIME                  CLIENT       TOKEN      TOOL                  DURATION  RESULT      SIZE
2026-11-08T09:13:40Z  claude-code  nightly    linear.search_issues  1.2s      tool_error  48 KiB
                                                                              Unknown filter: state=opne
```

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
Each keeps the same data, and the call log is never encrypted, because it holds
no credentials. See [Storage](../guide/storage) and
[`[storage]`](../reference/configuration#storage).
:::

The call log answers "what happened?" on this machine. To answer it with
graphs and alerts, read [What did agents call?](../guide/monitoring#what-did-agents-call)
and the next section.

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
