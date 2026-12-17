# 0025 — Push operator metrics over OTLP/HTTP with the OpenTelemetry Go SDK

Status: Accepted (2026-11-27). Sits beside the usage report of
[0020](./0020-opt-in-usage-telemetry) without changing it, and keeps the line
of [0014](./0014-call-log) on arguments and results.

## Context

The person running the daemon has `wayfindr status`, `wayfindr calls`, the
console, and the log. None of them can be graphed or alerted on, and none has
history beyond the call log's retention. Over time, an operator wants to know:

- Are my agents' calls succeeding, and are they slow? Per connector, and
  per tool if they want it.
- Which connectors need me (`needs_auth`, `auth_error`), and for how long?
- Later: is search finding tools, is the catalog fresh and embedded, are
  credentials about to break, and is the daemon itself keeping up?

This is the operator's data about their own gateway. It is not the usage
report of [0020](./0020-opt-in-usage-telemetry), which tells the maintainers
how Wayfindr is used out there. The audience, the switch, and the destination
all differ.

The first choice is how the numbers leave the daemon: a scraper pulls them, or
the daemon pushes them.

- **Scrape** means a `/metrics` route. The daemon's listener is loopback-only
  ([0003](./0003-single-daemon)), and a scraper rarely carries the client
  token, so the route would need its own opt-in listener, and a scraper that
  can't reach loopback needs a tunnel or a sidecar.
- **Push** means the daemon dials out to an endpoint the operator names. It
  needs no new inbound listener and no scrape credential, and it works from a
  laptop behind NAT or a tunnel.

Wayfindr is a personal daemon that often runs behind NAT, so push fits it
better. OTLP over HTTP is the one push protocol that every backend operators
use accepts: an OpenTelemetry collector, Grafana Cloud, Datadog, and
Prometheus 2.47 and later with its native OTLP receiver.

## Decision

**Push operator metrics over OTLP/HTTP, built on the OpenTelemetry Go SDK.**

- **One `[metrics]` table, off by default.** `enabled`, `endpoint`, `headers`,
  `interval`, `timeout`, and `detail` (see
  [Configuration](/reference/configuration#metrics)). A reload applies every
  key. `endpoint` is required when it is enabled, and metrics go to
  `<endpoint>/v1/metrics`. Nothing is created, counted, or sent while it is
  off.
- **The exporter's rules.** A periodic reader sends every `interval`, and each
  export has a `timeout`. A redirect is a failed export, as it is for the usage
  report. A failed export is logged at `warn` and not retried before the next
  interval, with header values masked in the log. A failure never affects a
  call, a search, or a sync: recording pushes into the SDK's in-memory
  aggregation, and the export runs off the request path. A shutdown flushes
  once, bounded by both `timeout` and the daemon's shutdown deadline. The
  export goes through `HTTPS_PROXY`, `HTTP_PROXY`, and `NO_PROXY`.
- **Only `[metrics]` configures the export.** The `OTEL_*` environment
  variables (`OTEL_EXPORTER_OTLP_*`, `OTEL_SERVICE_NAME`,
  `OTEL_RESOURCE_ATTRIBUTES`) do not change the endpoint, the headers, the
  temporality, or the resource. The SDK's environment handling would let a
  variable in the daemon's environment redirect or re-label operator data
  without the config saying so. Counters are cumulative.
- **Metadata only, the bar of 0014.** A metric carries names, counts, and
  times. A tool's arguments and results never appear in one, and neither does
  error text or a client's asserted name. The labels are the connector, the
  client token's name (never its value), the call's result, and an error Kind
  from a closed set. `detail = "detailed"` adds only the `tool` label. A
  connector or tool name the agent wrote that matches nothing configured is
  recorded as `unknown`, so an agent can't create series by guessing names.
- **Gauges are observed, not pushed.** A gauge reads the manager's current
  state when the SDK collects, so it can't drift from a missed event, and a
  reload can't leave a stale value behind. `wayfindr.connector.state` is 0/1:
  each connector reports 1 for its current state and 0 for each other state,
  and a removed connector's series stop.
- **Resource attributes.** Each export carries `service.name=wayfindr`,
  `service.version`, and a `service.instance.id` that is new at each daemon
  start and each rebuild of the exporter: a reload that changes the metrics
  settings, or a secret set that changes a header's value. A backend sees the
  counters start again at zero, which it handles as an ordinary restart. What
  the old exporter does first depends on the change. Turning metrics off, or
  changing `endpoint` or a header value, drops it without a final export, so
  nothing more reaches the old endpoint or the old credential's holder.
  Changing only `interval`, `timeout`, or `detail` flushes once to the same
  endpoint before the new exporter starts.
- **Credentials stay out of the file.** `headers` values may hold `${secret:…}`
  and `${env:…}` references, resolved by the daemon the way a connector's
  headers are. Setting a secret a header refers to rebuilds the exporter with
  the new value. A header that can't be resolved leaves metrics off, with an
  error naming the header: nothing is sent without the operator's auth.
- **Separate from the usage report.** `[metrics]` and `[telemetry]` are
  independent tables with independent destinations. `DO_NOT_TRACK` is about
  maintainer telemetry and keeps that meaning: it does not turn `[metrics]`
  off, because an operator who sets `[metrics]` and an `endpoint` has chosen
  where the data goes, and nothing about it reaches the maintainers.
- **One release ships every family the operator asked about.** Calls (volume,
  result, latency, errors), connector state and its transitions, search,
  catalog sync, token refresh, the call log, credential health, build
  information, and the Go runtime, all on the same mechanism. Call latency is a
  histogram with fixed bucket edges, in seconds: 0.005, 0.01, 0.025, 0.05, 0.1,
  0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, and 300. The
  [Metrics](/reference/metrics) page lists every instrument.

## Considered options

- **A Prometheus `/metrics` route** (`prometheus/client_golang`). The smaller
  dependency, and the format every Prometheus user knows. It needs an inbound
  listener the operator must expose and secure, which is new attack surface
  even when it is opt-in. It also reaches only scrapers, so a hosted backend
  needs an agent or a collector to scrape the daemon. Push to a collector,
  which can expose a Prometheus endpoint itself, covers the same users.
- **A hand-written OTLP JSON encoder** over `net/http`, with no SDK. No
  dependency tree, but Wayfindr would own aggregation, temporality, histogram
  buckets, cardinality limits, the periodic reader, and the Go runtime
  statistics, all of which the SDK already implements and tests. A later
  traces feature would need the SDK anyway, so the saving is temporary.
- **A custom `sdkmetric.Exporter` that drops gRPC.** It would avoid linking
  `google.golang.org/grpc` and save about 1.9 MB of the binary. Rejected: the
  traces follow-on would link the same gRPC tree anyway, so the saving is
  temporary, and Wayfindr would be left maintaining a port of the exporter's
  transform from SDK data to OTLP messages.
- **Sending through the usage report's collector.** It would put operator
  data on the maintainers' server, the one place it must not go.
- **A second listener for scrapes, opt-in.** It keeps the pull model and adds
  an address to secure and document. Push does the same job with nothing to
  listen on.

## Consequences

- **A dependency tree that is large for a single static binary.** The module
  adds `go.opentelemetry.io/otel`, its metric SDK, the OTLP/HTTP metric
  exporter with its protobuf types, and the contrib Go runtime instrumentation.
  All of it is pure Go, so the no-cgo build of
  [0002](./0002-go-single-binary) and the cross-compiled release targets are
  unchanged. The binary grows by about 5.7 MB, or 22%: `make build` (which
  strips with `-s -w`) went from 25.5 MB to 31.2 MB on darwin/arm64 when the
  daemon first imported the sink. Most of that is not the SDK but the protobuf
  and gRPC packages that `otlpmetrichttp` links in for the OTLP message types
  (`google.golang.org/protobuf`, `google.golang.org/grpc`,
  `go.opentelemetry.io/proto/otlp`), although the exporter sends over plain
  HTTP. [Design §1](https://github.com/atomicpages/wayfindr/blob/main/docs/internal/design/1-stack.md)
  lists the modules.
- **A new class of outbound request.** With `[metrics]` on, the daemon makes
  requests to an endpoint the operator chose, and to no one else. It is off by
  default, nothing is sent until the operator sets `enabled = true` (an
  `endpoint` alone does nothing), and the destination is the operator's, not
  the maintainers'. `SECURITY.md` and the
  security design list it beside the usage report.
- **Names leave the host, to the operator's endpoint.** Unlike the usage
  report, which drops names, these metrics carry connector names, client token
  names, and at the `detailed` tier tool names, because the operator's
  questions need them. They are metadata under the bar of
  [0014](./0014-call-log), and they are the operator's own, but they go to
  whatever the endpoint is: a hosted backend sees them. An operator who does
  not want that keeps `[metrics]` off or sends to their own collector.
- **`headers` are credentials sent to the endpoint.** A plain `http://`
  endpoint beyond the operator's own machine sends them in clear, and with
  `HTTP_PROXY` set a proxy on the way sees them in clear too. The page tells
  the operator to use `https`. Wayfindr does not stop it.
- **Cardinality is bounded by config, with one exception.** At the default
  tier the labels are the configured connectors, the client tokens, and closed
  sets, so series counts follow the config. `detailed` adds a series per tool
  per connector, which grows with the upstream's catalog. The SDK's
  per-instrument limit is the backstop. A tool's name is recorded only when the
  call reached the upstream, and `unknown` otherwise.
- **Counters restart at every start and every rebuild of the exporter.**
  A new `service.instance.id` marks it. The backend's rate functions handle a
  reset, and a total across a restart is the backend's to sum.
- **The usage report is unchanged.** `DO_NOT_TRACK`, the report's allowlist,
  and its proof-of-work stay as [0020](./0020-opt-in-usage-telemetry) set them.
  They have no counterpart here, because there is no collector of ours.
- **What this does not protect.** It does not make an endpoint trustworthy,
  and it does not hide a name from the endpoint's operator. A destination that
  forwards metrics onward (a vendor's agent, a shared collector) forwards the
  names with them. It sends nothing about a call's content, so it can't help
  an operator who wants those, and it does not replace the call log for
  looking at a single call.
- **The strongest case against.** A small, local-first tool gains a large
  library tree and a network client for a feature most users leave off, when a
  25-line `/metrics` handler would serve the Prometheus users who ask for it
  most. The answer is that the weight is paid by the binary, not by users who
  leave it off, that the same tree serves the traces feature that follows, and
  that an inbound listener is a worse risk than an outbound push to a host the
  operator wrote down. The measured cost is above; if it grows much past that,
  this decision is worth revisiting.
