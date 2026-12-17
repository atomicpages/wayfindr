# Monitoring

Six commands show what Wayfindr and your agents are doing. Each asks the running
daemon, except `logs`, which reads its log file. To graph these numbers and
alert on them, [export metrics](#export-metrics) to your own backend.

| You want to know                                  | Run                                    |
| ------------------------------------------------- | -------------------------------------- |
| Whether every connector works, and what to fix    | `wayfindr status`                      |
| Which tools agents called, and how each call went | `wayfindr calls`                       |
| What the daemon did, in detail                    | `wayfindr logs`                        |
| Why search ranks a tool where it does             | `wayfindr search <query> --explain`    |
| Which of a connector's tools agents can use       | `wayfindr connector tools <connector>` |
| What agents get in a project or profile           | `wayfindr scope [--profile <name>]`    |

## Is every connector working?

```sh
wayfindr status
```

```text
CONNECTOR  STATE       TOOLS          LAST SYNC             TOKEN EXPIRES
github     ready       38 (4 hidden)  2026-11-08T09:00:12Z  -
linear     ready       23             2026-11-08T09:00:14Z  2026-11-08T17:00:00Z
slack      needs_auth  0              never                 -

slack: The connector has not been authorized yet.
  Open the link to authorize it.
  http://127.0.0.1:7777/auth/slack

Warnings:
  linear: The access token expires at 2026-11-08T17:00:00Z and cannot be refreshed.
    Authorize again before then to avoid an interruption.
    http://127.0.0.1:7777/auth/linear
```

Every connector should be `ready`. Under the table, each one that isn't gets
what is wrong and how to fix it. **Warnings** lists what will break unless you
act, such as a token that can't be refreshed or a client certificate about to
expire (`certificate_expiring`, 7 days ahead), before it does. Your agent gets
the same advice in every `search_tools` result.

To check from a script or a scheduled job, add `--check`. It prints the same,
and exits `2` when a connector isn't `ready`, has a warning, or the daemon
reports a config error, `0` when all is well, and `1` when it can't ask the
daemon:

```sh
wayfindr status --check > /dev/null || echo "wayfindr needs attention"
```

When remote clients have calls waiting for your
[approval](./access/scoped-tokens#approval-gates), `status` ends with
``2 approvals waiting. Review them with `wayfindr approvals`.`` That count isn't
in `--json` and doesn't change `--check`'s exit code.

- [Troubleshooting](./troubleshooting#connector-states) explains each state and
  [each warning](./troubleshooting#warnings).
- [`wayfindr status`](/reference/cli#wayfindr-status) has every column, section,
  and the `--json` fields.

## What did agents call?

The daemon records every `call_tool` call in its call log: when it arrived,
which client and client token made it, which tool, how long the upstream took,
how it ended, and how big the result was. A call that didn't end `ok` also keeps
the error the agent got back, shown under its row. Arguments and results are
never stored, only the result's size.

```sh
wayfindr calls                            # the last 50 calls in 24 hours
wayfindr calls --since 7d --errors        # what failed this week
wayfindr calls --since 48h --limit 1000   # up to 1000 calls in two days
wayfindr calls --connector github --json  # one connector, as JSON
```

```text
TIME                  CLIENT       TOKEN           TOOL                  DURATION  RESULT      SIZE
2026-11-08T09:14:02Z  claude-code  default         linear.create_issue   412ms     ok          312 B
2026-11-08T09:13:40Z  claude-code  default         linear.search_issues  1.2s      tool_error  48 KiB
                                                                                   Unknown filter: state=opne
2026-11-08T09:13:32Z  claude-code  default         linear.list_issues    2.3s      ok          1.2 MiB
```

A `rejected` call never reached the upstream: the agent guessed a tool name that
doesn't exist, sent arguments that don't match the tool's schema, or called a
tool that a [tools list, profile, or project scope](./access/#what-agents-see)
hides. It is also what a remote client's call shows when it needs your
approval and doesn't have it: the reason is `pending`, `denied`, `expired`,
`queue_full`, `ambiguous`, or `too_large`, and `wayfindr approvals` lists the calls that wait
([why](./troubleshooting#a-call-waits-for-your-approval)). A `failed` call did reach it, or tried to, and the reason says why. The
client shows as `-` when it didn't send its name. The token is `default` or the
name of a [scoped client token](./access/scoped-tokens); the client can't choose
it.

SIZE is the length of the result's JSON encoding, so it shows which tools return
the most. The client receives a few bytes more, since the protocol adds its own
envelope around the result. It is `-` for a call that returned no result, such
as one that was `rejected` or `failed`, for an `input_required` call, and for
calls logged before sizes were recorded. Add
`--json` to get the exact byte count as `result_bytes`. The
[console's Calls page](./console) shows the same column.

`calls` lists at most 50 calls, newest first, and doesn't say when there are
more. Raise `--limit` up to 1000. `--since` takes days, hours, minutes, or
seconds, such as `7d`, `1d12h`, `36h`, or `90m`; `--since 0` searches the whole
log.

When nothing matches, `calls` prints `No calls match.` Calls are kept for 30
days, then deleted. Change that with
[`[calls] retention`](/reference/configuration#calls), or set it to `"0s"` to
turn the log off; `calls` then ends with
`The call log is off: [calls] retention is 0s, so no calls are recorded.` See
[`wayfindr calls`](/reference/cli#wayfindr-calls) for every result and reason.

## What is the daemon doing?

```sh
wayfindr logs -n 20               # the last 20 lines
wayfindr logs -f                  # keep printing new lines until Ctrl-C
```

This prints `wayfindr.log` in the data directory, the log of a daemon started
with `wayfindr start`, by the shim, or as a login service. A daemon run with
`wayfindr start --foreground` logs to its terminal instead.

Each line is one JSON object. Every connector state change is logged with its
reason, which has more detail than the advice `status` prints:

```json
{
  "level": "warn",
  "connector": "broken",
  "state": "unreachable",
  "reason": "unreachable (spawn_failed): start stdio child: fork/exec /nonexistent/mcp-server: no such file or directory",
  "message": "connector state changed"
}
```

For more detail, restart the daemon with `--log-level debug`. See
[`wayfindr logs`](/reference/cli#wayfindr-logs) and
[Log file](/reference/paths-and-environment#log-file).

## Why a tool ranks where it does

`wayfindr search` runs the same search an agent's `search_tools` runs and prints
the page it would get. `--explain` replaces the SUMMARY column with the scores:

```sh
wayfindr search open a ticket --explain
```

```text
Embeddings: on (text-embedding-3-small)

RANK  TOOL                 FUSED   LEXICAL   VECTOR
1     linear.create_issue  0.3095  #2  7.41  #1  0.712
2     github.create_issue  0.2917  #1  7.88  #3  0.655
3     jira.create_ticket   0.1429  -         #2  0.690
```

- **The header** says whether this run embedded the query. `off` means no
  embedding provider is configured. `failed (…)` means the provider failed just
  now, so this search is lexical only. An agent's earlier search may have gone
  the other way: a provider can fail once and recover.
- **LEXICAL** is where the tool placed on word matching, and its score. `-`
  means none of your words matched it.
- **VECTOR** is where it placed on meaning, and its cosine similarity to the
  query (1 is identical). `-` means it was not among the 50 nearest, search is
  lexical only, or the tool has no embedding from the current model yet, as just
  after you change `embedding.model`.
- **FUSED** combines the two: 1 / (5 + rank) for each ranking the tool is in. A
  tool that places well in both beats one that places first in only one, but a
  first place counts for more than two places further down. A tool whose name is
  your query comes first whatever its FUSED score
  ([How search works](./search#matching)).

Ranks count over your whole catalog. With `--connector`, the other connectors'
tools are dropped after ranking, so the ranks shown can skip numbers.
[How search works](./search) explains the rankings, and
[`wayfindr search`](/reference/cli#wayfindr-search) has every flag.

## Which tools can agents use?

```sh
wayfindr connector tools gmail
```

```text
TOOL           CLASS        EXPOSED  REQUIRED ARGS
create_draft   write        yes      2
delete_thread  destructive  no       1
get_thread     read         yes      1
send_message   write        no       3

2 of 4 tools exposed.
```

This lists every tool the upstream serves now, its class from the upstream's
annotations, whether the connector's tools list lets agents see it, and how
many arguments it requires. Use it to write a [tools list](./access/tools-lists),
or pick a tool to [try by hand](./testing-tools). `wayfindr status` shows the same
count as `38 (4 hidden)`. See
[`wayfindr connector tools`](/reference/cli#wayfindr-connector-tools).

## What do agents get in a project?

Run `wayfindr scope` in the project's directory to see which
[project scope](./access/project-scopes) applies there and which connectors it
lets agents use. Add `--profile <name>` to apply a [profile](./access/profiles)
too, and a connector name to list its tools with every layer applied:

```sh
cd ~/src/acme-api
wayfindr scope --profile acme
```

```text
Profile: acme
Project scope: /Users/you/src/acme-api/.wayfindr.toml

CONNECTOR  IN SCOPE  PROFILE TOOLS  SCOPE TOOLS
github     yes       @read          @read, create_pull_request
gmail      no        -              -
linear     yes       as configured  as configured
```

See [`wayfindr scope`](/reference/cli#wayfindr-scope).

## Export metrics

The commands above show what is true now. To see a trend, such as calls that
started failing on Tuesday, or to get paged when a connector needs you, send
Wayfindr's metrics to a backend you already run. You get graphs, history beyond
the call log's retention, and alerts.

It is off until you turn it on. Add a `[metrics]` block with `enabled = true`
and the address of an OpenTelemetry receiver:

```toml
[metrics]
enabled  = true
endpoint = "http://127.0.0.1:4318"
```

Save the file. The daemon applies it on reload, with no restart. Within a
minute (`interval`, 60 seconds by default), your backend starts receiving
metrics. `endpoint` is the receiver's base URL, with no `/v1/metrics` on the
end. Without `enabled = true`, an `endpoint` does nothing.

### An OpenTelemetry Collector on the same host

The block above is already this setup. Run a Collector with its `otlp` receiver's
HTTP protocol on port 4318, and have its pipeline forward metrics to whatever
you store them in. Because the Collector is on your own machine, plain `http://`
is fine.

### Grafana Cloud

Use your stack's OTLP gateway URL, from its connection page, and put the
credential in a secret. Grafana Cloud takes Basic authentication: your instance
ID and an access token, joined with a colon and base64-encoded.

```sh
printf '%s' "$(printf '%s' '<instance-id>:<token>' | base64 | tr -d '\n')" | wayfindr secret set grafana-otlp
```

```toml
[metrics]
enabled  = true
endpoint = "https://otlp-gateway-<zone>.grafana.net/otlp"
headers  = { Authorization = "Basic ${secret:grafana-otlp}" }
```

The file holds only the reference. If the secret isn't set, the daemon sends
nothing and logs an error that names the header; setting the secret starts the
export.

### Prometheus

Prometheus can take OTLP directly. Use Prometheus 3.0 or later and start it with
`--web.enable-otlp-receiver`. On 2.47 to 2.55, start it with
`--enable-feature=otlp-write-receiver` instead. Then point Wayfindr at its OTLP
path:

```toml
[metrics]
enabled  = true
endpoint = "http://localhost:9090/api/v1/otlp"
```

Prometheus renames metrics on the way in: dots become underscores, a counter
gets `_total`, and a unit in seconds gets `_seconds`. The queries below use the
names you will see in Prometheus. In a backend that keeps OpenTelemetry names,
use the names in the [metrics list](/reference/metrics#metrics), such as
`wayfindr.calls`.

For Datadog and other receivers, see
[Where to send metrics](/reference/metrics#where-to-send-metrics).

### Questions to ask

| Question                                        | Watch                                                                        | Query                                                                                     |
| ----------------------------------------------- | ---------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------- |
| Are calls failing?                              | `wayfindr.calls`, by `result`                                                | `sum by (connector) (rate(wayfindr_calls_total{result=~"rejected\|failed"}[5m]))`        |
| Is search degraded to lexical?                  | `wayfindr.searches`, by `mode`                                               | `sum(rate(wayfindr_searches_total{mode="failed"}[15m]))`                                  |
| Which connectors need me?                       | `wayfindr.connector.state`, `wayfindr.health.warnings`                       | `wayfindr_connector_state{state=~"needs_auth\|auth_error\|unreachable"} == 1`, `max by (connector, code) (wayfindr_health_warnings) == 1` |
| Is the catalog fully embedded?                  | `wayfindr.catalog.embed.pending`                                             | `wayfindr_catalog_embed_pending > 0`                                                      |
| Is the call log dropping calls?                  | `wayfindr.calllog.dropped`                                                   | `increase(wayfindr_calllog_dropped_total[1h]) > 0`                                        |

What each answer means:

- **Calls.** `result` is `ok`, `tool_error`, `rejected`, `failed`, or
  `input_required`, as in [`wayfindr calls`](/reference/cli#wayfindr-calls). A
  `tool_error` is the tool's own answer; `rejected` and `failed` are the ones
  Wayfindr counts again in `wayfindr.call.errors`, by kind. Alert on a rate of
  `rejected` and `failed` together, not on any single call; a `tool_error` is the
  tool's own answer, so it is not counted here.
- **Search.** `mode="failed"` means the embedding provider failed and the search
  answered from lexical matching only. A steady rate means the provider is down
  or too slow; `wayfindr.search.embed.errors` says whether it timed out.
  `mode="off"` is expected when you have no embedding provider.
- **Connectors.** `wayfindr.connector.state` is `1` for each connector's current
  state and `0` for the others, so the query above lists the connectors that
  aren't working. `wayfindr.health.warnings` is `1` for each connector and
  `code` that has a [warning](./troubleshooting#warnings) now, such as a token
  that can't be refreshed, and `0` when it clears. It fires before the connector
  breaks, the way `wayfindr status` lists **Warnings**.
- **Embeddings.** `wayfindr.catalog.embed.pending` is how many catalog entries
  the current embedding model hasn't embedded. It is briefly above zero after a
  sync or a model change. Alert on it staying above zero, for example for
  30 minutes. It has no point while no embedding provider is configured.
- **Call log.** The call log writes in the background, so a call never waits for
  it. When its queue is full, calls are dropped, and `wayfindr calls` is missing
  them. `wayfindr.calllog.queue` is how full the queue is now, and
  `wayfindr.calllog.write.duration` is how long a write takes, which is where a
  slow store shows first. Any increase in `wayfindr.calllog.dropped` is worth a
  look.

### What leaves your machine

- **Only with `enabled = true`.** Until then, nothing is recorded or sent.
- **Only to your endpoint.** Nothing goes to the Wayfindr maintainers, and it is
  separate from the [usage report](/reference/telemetry). `OTEL_*` environment
  variables can't redirect it.
- **Metadata only.** Names, counts, and times. Never a tool's arguments or
  results, the text of an error, or a credential. The metrics do carry the names
  you chose, such as connector and client token names, so a hosted backend sees
  them. Set `detail = "detailed"` to add tool names too, at the cost of more
  series.

A failed export is logged and tried again at the next interval; it never slows a
call. Prefer an `https://` endpoint for anything that isn't on your machine,
because your `headers` carry credentials. See
[Metrics](/reference/metrics) for every metric and label, the detail tiers, and
what an export carries, and [Security](./security#metrics-export) for the edges.
