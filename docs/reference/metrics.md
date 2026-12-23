# Metrics

Every operator metric the daemon pushes to the OpenTelemetry endpoint you
choose, and what each one carries. What operator metrics are, and who reads
them, is in [Operator metrics](../learn/observing#operator-metrics).

**It is off unless you turn it on.** Nothing is recorded or sent until you set
`enabled = true`. An `endpoint` alone does nothing.

```toml
[metrics]
enabled  = true
endpoint = "http://localhost:4318"
```

The daemon applies the change when it reloads the config; no restart is needed.
Every key is in [Configuration](./configuration#metrics). Only `[metrics]`
configures the export: the `OTEL_*` environment variables (such as
`OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_EXPORTER_OTLP_HEADERS`,
`OTEL_SERVICE_NAME`, and `OTEL_RESOURCE_ATTRIBUTES`) do not change where the
metrics go, their headers, their temporality, or their resource attributes.

`[metrics]` never sends anything to the maintainers, and `DO_NOT_TRACK`
doesn't apply to it: you chose the endpoint. The [usage report](./telemetry)
has its own switch and its own destination.

## What leaves your machine

Every `interval`, the daemon sends an OTLP/HTTP `POST` to
`<endpoint>/v1/metrics`, with the `headers` you set. It carries:

Concept: [Operator metrics](../learn/observing#operator-metrics).

- the metrics below, with their labels;
- [resource attributes](#resource-attributes) that say which daemon sent them.

It never carries a tool's arguments or results, a call's error text, a
credential, or the name a client says it is. It does carry names you chose:
connector names, client token names, and, at the `detailed` tier, tool names.
They go to your endpoint, so if that is a hosted service, the service sees them.
Turning on [capture](./configuration#capture) changes none of that: what it
keeps of a call never reaches the metrics, and neither does a fingerprint.

A failed export is logged at `warn`, with header values masked, and tried
again at the next `interval`. A redirect counts as a failure. An export never
slows or fails a call.

The export honors `HTTPS_PROXY`, `HTTP_PROXY`, and `NO_PROXY`. When the daemon
stops, it sends one last export. That export is bounded by both `timeout` and
the daemon's shutdown deadline, so a slow endpoint can't hold the daemon up.

## Metrics

Concept: [Operator metrics](../learn/observing#operator-metrics).

| Metric                                 | Type      | Unit           | Labels                                   |
| -------------------------------------- | --------- | -------------- | ---------------------------------------- |
| `wayfindr.calls`                       | counter   | `{call}`       | `connector`, `token`, `result`, `tool`\* |
| `wayfindr.call.duration`               | histogram | `s`            | `connector`, `tool`\*                    |
| `wayfindr.call.errors`                 | counter   | `{error}`      | `connector`, `error_kind`                |
| `wayfindr.connector.state`             | gauge     |                | `connector`, `state`                     |
| `wayfindr.connector.state.transitions` | counter   | `{transition}` | `connector`, `from`, `to`                |
| `wayfindr.searches`                    | counter   | `{search}`     | `token`, `kind`, `mode`, `result`        |
| `wayfindr.search.duration`             | histogram | `s`            | `kind`                                   |
| `wayfindr.search.results`              | histogram | `{tool}`       |                                          |
| `wayfindr.search.embed.duration`       | histogram | `s`            |                                          |
| `wayfindr.search.embed.errors`         | counter   | `{error}`      | `class`                                  |
| `wayfindr.catalog.syncs`               | counter   | `{sync}`       | `connector`, `result`                    |
| `wayfindr.catalog.sync.duration`       | histogram | `s`            | `connector`                              |
| `wayfindr.catalog.tools`               | gauge     |                | `connector`                              |
| `wayfindr.catalog.embed.pending`       | gauge     |                |                                          |
| `wayfindr.token.refreshes`             | counter   | `{refresh}`    | `connector`, `outcome`                   |
| `wayfindr.health.warnings`             | gauge     |                | `connector`, `code`                      |
| `wayfindr.calllog.queue`               | gauge     | `{call}`       |                                          |
| `wayfindr.calllog.dropped`             | counter   | `{call}`       |                                          |
| `wayfindr.calllog.write.duration`      | histogram | `s`            | `result`                                 |
| `wayfindr.build`                       | gauge     |                | `version`, `commit`, `store`             |

\* `tool` appears only at `detail = "detailed"`. See [Detail tiers](#detail-tiers).

The Go runtime metrics (goroutines, memory, garbage collection) come with them,
from the OpenTelemetry Go runtime instrumentation. Their names and units are
that library's, and follow its version.

### Calls

`wayfindr.calls` counts every `call_tool` call, the same calls
[`wayfindr calls`](./cli#wayfindr-calls) lists.

Concept: [The call log](../learn/observing#the-call-log).

| Label       | Values                                                                                                                 |
| ----------- | ---------------------------------------------------------------------------------------------------------------------- |
| `connector` | A configured connector's name, or `unknown`.                                                                           |
| `token`     | The name of the client token the call authenticated with: `default` or a scoped token's name. Never the token's value. |
| `result`    | `ok`, `tool_error`, `rejected`, `failed`, or `input_required`, as in [`wayfindr calls`](./cli#wayfindr-calls).         |
| `tool`      | At the `detailed` tier: the upstream tool's name, or `unknown`.                                                        |

`wayfindr.call.duration` records how long Wayfindr spent on the upstream call,
in seconds, connecting included. It is recorded only for calls that were handed
to the upstream. A call Wayfindr refused first (`rejected`) has no duration, so
the histogram's count is lower than `wayfindr.calls`. A connector that fails at
once, such as one in `needs_auth`, records a duration near zero. The histogram's
bucket edges, in seconds, are 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5,
5, 10, 30, 60, 120, and 300.

`wayfindr.call.errors` counts the calls that ended `rejected` or `failed`, by
the error's kind: a short fixed word such as `needs_auth`, `unreachable`,
`unknown_tool`, or `invalid_arguments`. It never holds the error text. A
`tool_error` is the tool's own answer, not Wayfindr's, and is counted only in
`wayfindr.calls`.

### Connectors

`wayfindr.connector.state` is `1` or `0`. Each connector reports `1` for its
current [state](../guide/monitoring#is-every-connector-working) and `0` for each
of the other states: `starting`, `ready`, `needs_auth`, `auth_error`, and
`unreachable`. Read it when the daemon exports, so it always shows what is true
now. When you remove a connector, its series stop.

Concept: [Connector states](../learn/connectors#connector-states).

`wayfindr.connector.state.transitions` counts each change of a connector's
state, from one to the next. The first change of a connector after the daemon
starts has `from="unknown"`.

### Searches

`wayfindr.searches` counts every `search_tools` call: a query search and a
lookup by tool name. A call that failed is counted too, with `result="error"`.

Concept: [Hybrid search](../learn/search#hybrid-search).

| Label    | Values                                                                                                                  |
| -------- | ----------------------------------------------------------------------------------------------------------------------- |
| `token`  | The name of the client token that searched: `default` or a scoped token's name, or `unknown`. Never the token's value.  |
| `kind`   | `search` for a query, `names` for a lookup by name. A request refused before its form was known counts as `search`.     |
| `mode`   | How the query was matched: `off` (no embedding), `on` (embedding used), `failed` (embedding failed; lexical results), or `none` for a call with no mode, such as a `names` lookup. |
| `result` | `ok` or `error`.                                                                                                        |

`wayfindr.search.duration` records how long each search took, in seconds, by
`kind`. Its bucket edges are 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1,
0.25, 0.5, 1, 2.5, 5, and 10.

`wayfindr.search.results` records how many tools each search returned. It has no
labels. Its bucket edges are 0, 1, 2, 5, 10, 20, 50, and 100. A search that
returned an error records nothing, so its count is lower than
`wayfindr.searches`. A `names` lookup that finds none of its names returns an
error, so it shows as `wayfindr.searches{kind="names", result="error"}`, not as
a zero here.

`wayfindr.search.embed.duration` records the time the embedding provider took
for a query, in seconds, with the same bucket edges as `wayfindr.search.duration`.
It has no labels. A search whose query was already cached, or that used no
embedding provider, records nothing, so its count is lower than
`wayfindr.searches`.

`wayfindr.search.embed.errors` counts the failed query embeddings, by `class`:
`timeout` when the provider didn't answer within `embedding.timeout`, or
`provider` for any other failure. The search itself still answers, from lexical
matching (`mode="failed"`). A client that disconnected while its query was being
embedded is not counted: the provider didn't fail.

### Catalog

`wayfindr.catalog.syncs` counts every sync of a connector's tool list into the
catalog, whoever started it: a connect, a poll, or a change the connector
announced. A sync that was cut short is not counted: one cancelled because the
daemon is stopping, and one of a connector that was removed while the sync ran.

Concept: [The catalog](../learn/search#the-catalog).

| Label       | Values                                                       |
| ----------- | ------------------------------------------------------------ |
| `connector` | A configured connector's name, or `unknown`.                 |
| `result`    | `ok` or `error`.                                             |

`wayfindr.catalog.sync.duration` records how long each sync took, in seconds,
from listing the tools through writing the catalog, by `connector`. Its bucket
edges are those of `wayfindr.call.duration`.

`wayfindr.catalog.tools` is how many tools each configured connector has in the
catalog, as of its last successful sync, after the connector's
[`tools`](./configuration#tools) list leaves out the ones it hides. A failed sync leaves
the last count. When you remove a connector, its series stop. A connector
that hasn't synced since the daemon started has no point yet.

`wayfindr.catalog.embed.pending` is how many catalog entries the current
[embedding](./configuration#embedding) model hasn't embedded yet. It has no
labels. It has no point while no embedding provider is configured, and none for
an export in which the daemon couldn't count: the store was slow to answer (more
than half of the `[metrics]` `timeout`, at most two seconds) or failed. A value that stays above
zero after a sync means the provider is failing or still working through the
catalog.

### Token refreshes

`wayfindr.token.refreshes` counts the refreshes of a connector's OAuth access
token, whoever's call needed one. Calls that share one refresh count once.
Nothing is counted when no refresh was attempted: the daemon was stopping,
another refresh had already renewed the token, no refresh token was stored, or
the stored credential couldn't be read.

Concept: [Token refresh](../learn/credentials#token-refresh).

| Label       | Values                                                                                                                                         |
| ----------- | ---------------------------------------------------------------------------------------------------------------------------------------------- |
| `connector` | A configured connector's name, or `unknown`.                                                                                                   |
| `outcome`   | `ok`; `replaced` (the credential changed while the refresh ran, by a newer authorization or a revoke, so the refresh's answer was discarded); `failed` (the refresh didn't succeed, including failures before any token request: discovery or TLS setup, an authorization server change, or a missing or unreadable client); or `lost` (the authorization server may have rotated the refresh token, but its answer couldn't be read or stored, so the connector needs authorizing again). |

### Health

`wayfindr.health.warnings` is `1` or `0`. The daemon checks every connector's
[warnings](../guide/troubleshooting#warnings) when it starts and every 15
minutes after. For each configured connector, the gauge reports `1` for each
`code` that applies and `0` for each other code, so a warning you fixed drops to
`0` at the next check instead of leaving a `1` behind. Alert on
`wayfindr_health_warnings == 1` to hear of an expiring credential before it
fails.

| Label       | Values                                                                                                                      |
| ----------- | --------------------------------------------------------------------------------------------------------------------------- |
| `connector` | A configured connector's name. When you remove a connector, its series stop.                                                |
| `code`      | `no_refresh`, `refresh_expiring`, `registration_expiring`, `certificate_expiring`, or `stuck`, as in the [warnings table](../guide/troubleshooting#warnings). |

The gauge shows what the last check found, which is not always what is true
now: a warning shows up at the next check, up to 15 minutes later, and a
connector you add reports `0` for every code until its first check, even if it
already has a warning. Before the first check after the daemon starts, the
gauge has no points. A `no_refresh` warning for a token that
expires in more than a day is a note, which `wayfindr status` shows but the log
and this gauge do not. A connector whose credential the daemon couldn't read
keeps the warnings it had at the last check that could.

### Call log

These metrics are about the [call log](./configuration#calls), not about the
calls themselves. The call log writes each call to the store off the call's
path, from a queue of 256 calls. While `calls.retention` is `"0s"` no call is queued
or written, so the queue stays at `0` and the other two record nothing.

`wayfindr.calllog.queue` is how many calls wait in the queue now. It has no
labels. A value that stays near 256 means the store can't keep up.

`wayfindr.calllog.dropped` counts the calls that were not recorded because the
queue was full. It has no labels. Calls dropped at shutdown appear only in the
log. The calls themselves were still made and are still in
`wayfindr.calls`. Any increase is worth an alert; the daemon logs the same
event at `warn` as `call log full; calls not recorded`.

`wayfindr.calllog.write.duration` records how long each write of a call to the
store took, in seconds, by `result` (`ok` or `error`). A write that times out
(one second) is an `error`. Its bucket edges are those of
`wayfindr.search.duration`.

### Build

`wayfindr.build` is always `1`. Its labels say which build is running: the
`version` and `commit`, and the `store` driver (`sqlite` or `postgres`).

## Detail tiers

`detail` in [`[metrics]`](./configuration#detail) sets which labels the call
metrics carry.

Concept: [Operator metrics](../learn/observing#operator-metrics).

| `detail`     | Call metrics are labeled by        | Series grow with                                      |
| ------------ | ---------------------------------- | ----------------------------------------------------- |
| `"core"`     | connector, token, result           | Your connectors, tokens, and a short list of results. |
| `"detailed"` | The same, plus the upstream `tool` | Also every tool that agents call on each connector.   |

`detailed` is for finding which tool is slow or failing. It costs more series
in your backend, which some hosted plans bill for. No tier adds the client's
own name, because a client asserts it and the token already tells your agents
apart.

### The `unknown` label

An agent chooses the connector and tool name in each call, and it can write one
that doesn't exist. Wayfindr never turns such a name into a label, so an agent
that guesses can't create series.

- `connector` is `unknown` when the agent named a connector that isn't
  configured. The same holds for the catalog and token metrics: a connector
  the config doesn't name is `unknown`, such as one removed while its token
  refresh ran.
- `token` is `unknown` when the daemon couldn't tell which token a call or
  search used.
- `tool` is `unknown` unless the call reached the upstream. A call that never
  got that far, such as one Wayfindr refused first, has `tool="unknown"` at the
  `detailed` tier.

## Resource attributes

Every export carries these attributes, which describe the daemon and not a single
metric:

Concept: [Operator metrics](../learn/observing#operator-metrics).

| Attribute             | Value                                                                  |
| --------------------- | ---------------------------------------------------------------------- |
| `service.name`        | `wayfindr`                                                             |
| `service.version`     | The release you run, as `wayfindr version` shows it.                   |
| `service.instance.id` | A random ID, new each time the daemon starts or rebuilds its exporter. |

The `OTEL_RESOURCE_ATTRIBUTES` and `OTEL_SERVICE_NAME` variables don't change
these. Counters are cumulative.

The daemon rebuilds its exporter when a reload changes `[metrics]`, and when
you set a secret that one of its `headers` uses to a new value. What the old
exporter does first depends on the change:

| Change                                                                      | The old exporter                                                          |
| --------------------------------------------------------------------------- | ------------------------------------------------------------------------- |
| Turn `[metrics]` off, or change `endpoint` or a header value (a secret too) | Is dropped without a final export: nothing more goes to the old endpoint. |
| Change only `interval`, `timeout`, or `detail`                              | Flushes once to the same endpoint, then the new exporter starts.          |

Because `service.instance.id` changes, your backend sees every counter start
again from zero after a daemon start or a rebuild. That is expected. Functions
such as Prometheus's `rate()` and `increase()` handle a reset, and a backend
that keys series by instance shows the old instance's series ending and a new
one beginning.

## Where to send metrics

Set `endpoint` to the base URL of an OTLP/HTTP receiver, with no `/v1/metrics`
on the end; Wayfindr adds it. Put credentials in `headers`, as a
`${secret:…}` reference, so they stay out of the file.

Concept: [Operator metrics](../learn/observing#operator-metrics).

| Backend                    | `endpoint`                                     | Notes                                                                                                                                  |
| -------------------------- | ---------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------- |
| OpenTelemetry Collector    | `http://localhost:4318`                        | The `otlp` receiver's HTTP protocol, on port 4318 unless you changed it. The collector forwards to whatever you export to.             |
| Grafana Cloud              | `https://otlp-gateway-<zone>.grafana.net/otlp` | Your stack's OTLP gateway URL from its connection page. Set `Authorization` to `Basic` and your instance ID and token, base64-encoded. |
| Datadog                    | `http://localhost:4318`                        | The Datadog Agent's OTLP receiver, once you turn on its HTTP protocol in `datadog.yaml`. The Agent adds the API key.                   |
| Prometheus (3.0 or later)  | `http://localhost:9090/api/v1/otlp`            | Its native OTLP receiver, at `/api/v1/otlp/v1/metrics`. Start Prometheus with `--web.enable-otlp-receiver`; on 2.47 to 2.55, use `--enable-feature=otlp-write-receiver`. |

Prometheus renames metrics on the way in: dots become underscores, a counter
gets `_total`, and a unit in seconds gets `_seconds`. `wayfindr.calls` becomes
`wayfindr_calls_total`, and `wayfindr.call.duration` becomes the
`wayfindr_call_duration_seconds` histogram. For example, the calls per second
that didn't end `ok`, by connector:

```text
sum by (connector) (rate(wayfindr_calls_total{result!="ok"}[5m]))
```

The 95th percentile of upstream time per connector:

```text
histogram_quantile(0.95, sum by (le, connector) (rate(wayfindr_call_duration_seconds_bucket[5m])))
```

::: warning
`headers` carry credentials. Use an `https` endpoint for anything that isn't on
your own machine. Through a proxy (`HTTP_PROXY`, `HTTPS_PROXY`), an `http://`
endpoint shows the headers to the proxy in clear text.
:::
