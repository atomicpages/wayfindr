# See what agents called and what's broken

<a id="monitoring"></a>

At the end, you know which connectors need you, what agents called and how each
call went, and, with metrics exported, you get graphs and alerts in your own
backend.

**Before you start:** [The call log](../learn/observing#the-call-log) explains
what the daemon records about each call, and
[Operator metrics](../learn/observing#operator-metrics) what an export sends.
[Connector states](../learn/connectors#connector-states) explains what each
state means.

Seven commands show what Wayfindr and your agents are doing. Each asks the running
daemon, except `logs`, which reads its log file:

| You want to know                                  | Run                                                                                     |
| ------------------------------------------------- | --------------------------------------------------------------------------------------- |
| Whether every connector works, and what to fix    | [`wayfindr status`](../reference/cli#wayfindr-status)                                   |
| Which tools agents called, and how each call went | [`wayfindr calls`](../reference/cli#wayfindr-calls)                                     |
| What changed around the calls                     | [`wayfindr events`](../reference/cli#wayfindr-events)                                   |
| What the daemon did, in detail                    | [`wayfindr logs`](../reference/cli#wayfindr-logs)                                       |
| Why search ranks a tool where it does             | [`wayfindr search <query> --explain`](../reference/cli#wayfindr-search)                 |
| Which of a connector's tools agents can use       | [`wayfindr connector tools <connector>`](../reference/cli#wayfindr-connector-tools)     |
| What agents get in a project or profile           | [`wayfindr scope [--profile <name>]`](../reference/cli#wayfindr-scope)                  |

To graph these numbers and alert on them, [export metrics](#export-metrics) to
your own backend.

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

A working connector reads `ready`. For any other state,
[`wayfindr status`](../reference/cli#wayfindr-status) prints the fix under the
table. **Warnings** lists what will break unless you act, such as a token that
can't be refreshed or a client certificate about to expire, before it does.
Every [`search_tools`](../reference/meta-tools#search-tools) result gives your
agent the warnings due within a day. Each warning and when it fires is in
[Warnings](../reference/cli#warnings).

To check from a script or a scheduled job, add `--check`. It prints the same,
and exits `2` when a connector isn't `ready`, has a warning, or the daemon
reports a config error, `0` when all is well, and `1` when it can't ask the
daemon:

```sh
wayfindr status --check > /dev/null || echo "wayfindr needs attention"
```

When cloud agents have calls waiting for your
[approval](./access/scoped-tokens#approval-gates),
[`wayfindr status`](../reference/cli#wayfindr-status) ends with
``2 approvals waiting. Review them with `wayfindr approvals`.`` That count isn't
in `--json` and doesn't change `--check`'s exit code.

- [Troubleshooting](./troubleshooting#connector-states) gives the fix for each
  state and [each warning](./troubleshooting#warnings).
- [`wayfindr status`](../reference/cli#wayfindr-status) has every column,
  section, and the `--json` fields.

## What did agents call?

```sh
wayfindr calls                            # the last 50 calls in 24 hours
wayfindr calls --since 7d --errors        # what failed this week
wayfindr calls --since 48h --limit 1000   # up to 1000 calls in two days
wayfindr calls --repeats                  # the calls made more than once
wayfindr calls --connector github --json  # one connector, as JSON
```

The first rows of the first command's output:

```text
ID                                    TIME                  CLIENT        TOKEN           TOOL                     CLASS        DURATION  RESULT                     SIZE
0193f0c5-6b2e-7000-8000-000000000012  2026-11-08T09:14:02Z  claude-code   default         linear.create_issue ×3   write        412ms     ok                         312 B
0193f0c5-6b2e-7000-8000-000000000011  2026-11-08T09:13:40Z  claude-code   default         linear.search_issues ×2  read         1.2s      tool_error                 48 KiB
                                                                                                                                          Unknown filter: state=opne
0193f0c5-6b2e-7000-8000-000000000010  2026-11-08T09:13:32Z  claude-code   default         linear.list_issues       read         2.3s      ok                         1.2 MiB
```

A call that didn't end `ok` shows the error the agent got back under its row.
By default the log keeps a call's arguments and result only as sizes, and as a
fingerprint of each that shows when the same call was made again. With
[`[calls] capture`](../reference/configuration#capture) on for a tool's class,
it also keeps what the call sent and what came back, sealed with the master
key; [read one call in full](#read-one-call-in-full) to see them.

A `rejected` call never reached the upstream: the agent guessed a tool name that
doesn't exist, sent arguments that don't match the tool's schema, or called a
tool that a tools list, profile, or project scope hides. A cloud agent's call
that waits for your approval is `rejected` too, and
[`wayfindr approvals`](../reference/cli#wayfindr-approvals) lists it
([why](./troubleshooting#a-call-waits-for-your-approval)). A `failed` call did
reach the upstream, or tried to, and the reason says why. Every result and
reason is in [`wayfindr calls`](../reference/cli#wayfindr-calls).

ID is the call's id. The TOKEN column is `default` or the name of a
[scoped client token](./access/scoped-tokens), and the client can't choose it.
CLIENT is whatever name the client sends, and `-` when it sends none. CLASS is
the class of the tool the call resolved to: `read`, `write`, or `destructive`.
SIZE shows which tools return the most; `--json` gives the exact byte count as
`result_bytes`. A `×N` beside a tool means the same call was made N times: N
calls sent the same arguments through the same client token to the same tool.
That shows the call was made again. It doesn't show that the tool did the same
thing twice. The [console's Calls page](./console) shows the same, and links
each call to [its own page](./console#a-call-in-full).

To narrow the list, `--token`, `--tool`, `--class`, and `--chain` take a
client token's name, a qualified tool name (`connector.tool`), a class, and a
chain id, and `--repeats` lists only the calls that were made more than once.
To see everything recorded of one call, [read it in full](#read-one-call-in-full).

[`wayfindr calls`](../reference/cli#wayfindr-calls) lists at most 50 calls,
newest first, and doesn't say when there are more. Raise `--limit` up to 1000.
`--since` takes days, hours, minutes, or seconds, such as `7d`, `1d12h`, `36h`,
or `90m`; `--since 0` searches the whole log. When nothing matches, it prints
`No calls match.`

Calls are kept for 30 days, then deleted. Change that with
[`[calls] retention`](../reference/configuration#retention). Setting it to
`"0s"` turns the log off, and
[`wayfindr calls`](../reference/cli#wayfindr-calls) then ends with
`The call log is off: [calls] retention is 0s, so no calls are recorded.`

### Read one call in full

Copy a row's ID into
[`wayfindr calls show <id>`](../reference/cli#wayfindr-calls-show). It prints
every field recorded of the call, the definition it ran under, then the other
rounds of its chain. The [console's page for a call](./console#a-call-in-full)
shows the same fields, and the definition's hash.

```sh
wayfindr calls --class destructive --since 7d            # find the call
wayfindr calls show 0193f0c5-6b2e-7000-8000-000000000009  # read it
```

The **Capture** line says what became of the call's arguments and result:

| Capture   | What it means                                                                                                                                                                                                  |
| --------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `on`      | The call was captured. Its arguments and result are kept, sealed with the master key, and the two lines under **Capture** print them.                                                                          |
| `expired` | The call was captured, and its payloads were deleted after [`[calls] capture_retention`](../reference/configuration#capture-retention), 7 days by default. The row stays until `[calls] retention` has passed. |
| `off`     | The call was never captured: `capture` didn't list its tool's class, the call resolved no tool, or the daemon couldn't give the row its id, which means the system's random source failed and shouldn't happen. Nothing more is printed. |

Read the rest of the call for what it is:

- **A refusal.** `rejected`, with no duration: Wayfindr refused the call, and
  the tool never saw it. With capture on for the tool's class, a call refused
  after Wayfindr found the tool keeps its arguments, and so does a call that
  failed or asked the client a question. Each reads
  `No result came back.` on its result line, because none did. A call refused
  before the tool was found, for a name that isn't qualified or a tool the
  catalog doesn't have, reads `off`.
- **A dispatch.** A row with a duration says Wayfindr handed the call to the
  upstream, and records what came back: `ok`, `tool_error`, or `failed`. On a
  captured call, **Result** prints it, a result the tool marked as an error
  included. That is the upstream's report of what happened.
- **A confirmed effect.** No row shows one. A `×N` says the same call was made
  again. Whether the tool did the same thing twice is the tool's to say.

**The definition it ran under.** After **Definition hash** come the lines of
the definition the call resolved to, as the catalog held it when the call
arrived: its class, the tool's exact name, when Wayfindr first and last saw
it, when it stopped being current, and the definition itself. So a call that
failed on a schema reads against the schema it was checked with, not against
the tool's schema today.

| **Definition** reads                                                                                                                                                      | When                                                                                          |
| ------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------- |
| The definition's JSON                                                                                                                                                     | A kept version holds the row's hash.                                                          |
| `The version this call ran under is no longer stored: it was replaced before definitions were kept. Its definition hash is <hash>.`                                       | That definition was replaced before Wayfindr kept versions.                                   |
| `No definition is kept for this call: it was logged before definitions were kept, or it resolved no tool.`                                                                | The call was logged before definition hashes were, or it resolved no tool.                    |

To see when the tool's definition changed and what changed in it, read the
[event log](#what-changed-around-the-calls):
[`wayfindr events --connector <connector> --kind tool_changed`](../reference/cli#wayfindr-events)
lists its `tool changed` rows, each with the fields that differed and both
hashes, so the hash on the call's row says which side of a change it fell on.
What is kept, and for how long, is in
[The history of a tool's definition](../learn/observing#the-history-of-a-tool-s-definition).

A payload larger than
[`[calls] capture_max_bytes`](../reference/configuration#capture-max-bytes),
64 KiB by default, was cut to what fit. Its line is then labelled
`Arguments (cut at the cap; the rest was not kept):`, and what follows is the
start of the payload as it was kept: it may end mid-word, and it isn't valid
JSON. The rest is not in Wayfindr.

Captured payloads are deleted after
[`[calls] capture_retention`](../reference/configuration#capture-retention),
7 days by default, before their rows. That goes on after you turn capture off,
and after you turn the log off with `"0s"`, so payloads already stored still
expire.

## What is the daemon doing?

```sh
wayfindr logs -n 20               # the last 20 lines
wayfindr logs -f                  # keep printing new lines until Ctrl-C
```

This prints `wayfindr.log` in the data directory, the log of a daemon started
with [`wayfindr start`](../reference/cli#wayfindr-start), by the shim, or as a
login service. A daemon run with
[`wayfindr start --foreground`](../reference/cli#wayfindr-start) logs to its
terminal instead.

Each line is one JSON object. Every connector state change is logged with its
reason, which has more detail than the advice
[`wayfindr status`](../reference/cli#wayfindr-status) prints:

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
[`wayfindr logs`](../reference/cli#wayfindr-logs) and
[Log file](../reference/paths-and-environment#log-file).

When a captured payload can't be opened,
[`wayfindr calls show <id>`](../reference/cli#wayfindr-calls-show) and the
[console's page for a call](./console#a-call-in-full) say
`call payloads unavailable; see the daemon log`, and the log holds a line like
this:

```json
{
  "level": "error",
  "call_id": "0193f0c5-6b2e-7000-8000-000000000012",
  "reason": "tampered",
  "message": "open call payloads failed"
}
```

The `reason` is one of a closed set: the log never carries the error's text,
which could quote what an agent sent. The row is still in
[`wayfindr calls`](../reference/cli#wayfindr-calls), but the call can't be
read in full:

| Reason           | What it means                                                                                                      | What to do                                                                                                                                                                                                                                                                                                                                                                                                                                                          |
| ---------------- | ------------------------------------------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `tampered`       | The stored payload failed to authenticate: it was altered or truncated, or it was sealed under another master key. | After you restore a store under a new master key, every payload sealed under the old one fails this way: only the old key opens them. They're deleted after [`[calls] capture_retention`](../reference/configuration#capture-retention), and calls captured from now on are sealed under the new key. If you never changed the key, the store was altered or truncated: check it against a backup. See [Master key](../reference/paths-and-environment#master-key). |
| `unknown_format` | A sealed value this build can't open, as one from a newer Wayfindr.                                                | Upgrade Wayfindr and read the call again. If the latest release says it too, the store is damaged: check it against a backup.                                                                                                                                                                                                                                                                                                                                       |
| `open_failed`    | Anything else.                                                                                                     | Look at the daemon log around the line.                                                                                                                                                                                                                                                                                                                                                                                                                             |

## What changed around the calls?

The call log says what agents did. To know what changed around what they can
do: a tool a sync added or removed, a client token created or revoked, a
secret set, an approval you gave. Read the
[event log](../learn/observing#the-event-log):

```sh
wayfindr events                                 # the newest 50 events
wayfindr events --kind tool_changed --since 7d   # how tools changed this week
wayfindr events --kind approval_granted --kind approval_denied
```

[`wayfindr calls`](../reference/cli#wayfindr-calls) looks back a day, but
[`wayfindr events`](../reference/cli#wayfindr-events) covers the whole log by
default, since the log is already bounded by its retention. Each row gives the
time, the kind of change, the connector, what changed, and the detail in
words. The third command's output:

```text
TIME                  KIND              CONNECTOR  SUBJECT  DETAIL
2026-12-23T17:10:27Z  approval denied   linear     4550     tool linear.create_issue; token grok-bot@1798045813262; argument fingerprint f98e01bca776
2026-12-23T17:10:27Z  approval granted  linear     cfb4     tool linear.create_issue; token grok-bot@1798045813262; argument fingerprint baa7bb8a525f
```

To see the calls an approval held, list the calls of that client token and
tool, then [read each in full](#read-one-call-in-full):

```sh
wayfindr calls --token grok-bot --tool linear.create_issue --since 7d
```

A row belongs to the approval when **Approval** is the event's subject and
**Approval created** is the `created` time in its detail.

Events are kept for [`[events] retention`](../reference/configuration#events),
90 days by default. The log is not a complete record: a full queue drops an
event rather than slow a sync, and the daemon log says how many.

## Why a tool ranks where it does

```sh
wayfindr search open a ticket --explain
```

[`wayfindr search`](../reference/cli#wayfindr-search) runs the same search an
agent's [`search_tools`](../reference/meta-tools#search-tools) runs, and
`--explain` shows each tool's lexical, vector, and fused ranks. How to read
them is in [Why a tool ranks where it does](./search#why-a-tool-ranks-where-it-does).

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

This lists every tool the upstream serves now, its class, whether the
connector's tools list lets agents see it, and how many arguments it requires.
Use it to [write a tools list](./access/tools-lists), or pick a tool to
[try by hand](./testing-tools). See
[`wayfindr connector tools`](../reference/cli#wayfindr-connector-tools).

## What do agents get in a project?

Run [`wayfindr scope`](../reference/cli#wayfindr-scope) in the project's
directory to see which [project scope](./access/project-scopes) applies there
and which connectors it lets agents use. Add `--profile <name>` to apply a
[profile](./access/profiles) too, and a connector name to list its tools with
every layer applied:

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

## Export metrics

The commands above show what is true now. To see a trend, such as calls that
started failing on Tuesday, or to get paged when a connector needs you, send
Wayfindr's metrics to a backend you already run. You get graphs, history beyond
the call log's retention, and alerts.

Export is off until you turn it on. Add a
[`[metrics]`](../reference/configuration#metrics) block with `enabled = true`
and the address of an OpenTelemetry receiver:

```toml
[metrics]
enabled  = true
endpoint = "http://127.0.0.1:4318"
```

Save the file. The daemon applies it on reload, with no restart. Within a
minute ([`interval`](../reference/configuration#interval-and-timeout), 60
seconds by default), your backend starts receiving metrics.
[`endpoint`](../reference/configuration#endpoint) is the receiver's base URL,
with no `/v1/metrics` on the end. Without `enabled = true`, an
[`endpoint`](../reference/configuration#endpoint) does nothing.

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
use the names in the [metrics list](../reference/metrics#metrics), such as
[`wayfindr.calls`](../reference/metrics#calls).

For Datadog and other receivers, see
[Where to send metrics](../reference/metrics#where-to-send-metrics).

### Questions to ask

| Question                        | Watch                                                                                                                      | Query                                                                                                                                     |
| ------------------------------- | -------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------- |
| Are calls failing?              | [`wayfindr.calls`](../reference/metrics#calls), by `result`                                                                | `sum by (connector) (rate(wayfindr_calls_total{result=~"rejected\|failed"}[5m]))`                                                         |
| Is search degraded to lexical?  | [`wayfindr.searches`](../reference/metrics#searches), by `mode`                                                            | `sum(rate(wayfindr_searches_total{mode="failed"}[15m]))`                                                                                  |
| Which connectors need me?       | [`wayfindr.connector.state`](../reference/metrics#connectors), [`wayfindr.health.warnings`](../reference/metrics#health) | `wayfindr_connector_state{state=~"needs_auth\|auth_error\|unreachable"} == 1`, `max by (connector, code) (wayfindr_health_warnings) == 1` |
| Is the catalog fully embedded?  | [`wayfindr.catalog.embed.pending`](../reference/metrics#catalog)                                                           | `wayfindr_catalog_embed_pending > 0`                                                                                                      |
| Is the call log dropping calls? | [`wayfindr.calllog.dropped`](../reference/metrics#call-log)                                                                | `increase(wayfindr_calllog_dropped_total[1h]) > 0`                                                                                        |

What each answer means:

- **Calls.** `result` is `ok`, `tool_error`, `rejected`, `failed`, or
  `input_required`, as in [`wayfindr calls`](../reference/cli#wayfindr-calls).
  A `tool_error` is the tool's own answer.
  [`wayfindr.call.errors`](../reference/metrics#calls) counts only `rejected`
  and `failed` calls, by kind. Alert on a rate of `rejected` and `failed` together,
  not on any single call.
- **Search.** `mode="failed"` means the embedding provider failed and the search
  answered from lexical matching only. A steady rate means the provider is down
  or too slow; [`wayfindr.search.embed.errors`](../reference/metrics#searches)
  says whether it timed out. `mode="off"` is expected when you have no embedding
  provider.
- **Connectors.** [`wayfindr.connector.state`](../reference/metrics#connectors)
  is `1` for each connector's current state and `0` for the others, so the query
  above lists the connectors that aren't working.
  [`wayfindr.health.warnings`](../reference/metrics#health) is `1` for each
  connector and `code` that has a [warning](../reference/cli#warnings) now, such
  as a token that can't be refreshed, and `0` when it clears. It fires before
  the connector breaks, the way
  [`wayfindr status`](../reference/cli#wayfindr-status) lists **Warnings**.
- **Embeddings.** [`wayfindr.catalog.embed.pending`](../reference/metrics#catalog)
  is how many catalog entries the current embedding model hasn't embedded. It is
  briefly above zero after a sync or a model change. Alert on it staying above
  zero, for example for 30 minutes. It has no point while no embedding provider
  is configured.
- **Call log.** The call log writes in the background, so a call never waits for
  it. When its queue is full, calls are dropped, and
  [`wayfindr calls`](../reference/cli#wayfindr-calls) is missing them.
  [`wayfindr.calllog.queue`](../reference/metrics#call-log) is how full the
  queue is now, and
  [`wayfindr.calllog.write.duration`](../reference/metrics#call-log) is how long
  a write takes, which is where a slow store shows first. Any increase in
  [`wayfindr.calllog.dropped`](../reference/metrics#call-log) is worth a look.

### What leaves your machine

Only metadata, only to your [`endpoint`](../reference/configuration#endpoint),
and only with `enabled = true`: never a tool's arguments or results, the text of
an error, or a credential. The metrics do carry names you chose, such as
connector and client token names. The full list is in
[What leaves your machine](../reference/metrics#what-leaves-your-machine), and
the edges in [Metrics export](./security#metrics-export).

A failed export is logged and tried again at the next interval; it never slows a
call. Use an `https://` endpoint for anything that isn't on your machine,
because your [`headers`](../reference/configuration#headers) carry credentials.
