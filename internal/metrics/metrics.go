// Package metrics is the operator metrics sink (wayfindr-hx29): counters,
// histograms, and gauges about calls and connectors, pushed over OTLP/HTTP
// to an endpoint the operator runs. It is off unless [metrics] enables it,
// and then carries names, counts, and times only, never tool arguments or
// results.
//
// A Sink owns its own MeterProvider; nothing here touches the global one.
// The package's init silences OTel's global logger and error handler, the
// one OTel global it sets.
// daemon converts its events into the sink's types (Call, ConnectorState),
// reduces unknown connector and tool names to "unknown", and clips label
// values before they arrive, so this package imports only config, redact,
// zerolog, and the OTel modules (design §2). Gauges are observable: they
// read the functions in Options when a collection runs. The daemon builds a
// new Sink when the options change on reload, and each Sink has a fresh
// service.instance.id, so a backend sees the counters restart.
package metrics

import (
	"context"
	"crypto/rand"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"github.com/rs/zerolog"
	"go.opentelemetry.io/contrib/instrumentation/runtime"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/exemplar"
	"go.opentelemetry.io/otel/sdk/resource"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"

	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/redact"
)

const (
	// scopeName is the instrumentation scope of the wayfindr.* instruments.
	scopeName = "github.com/atomicpages/wayfindr/internal/metrics"
	// serviceName is the resource's service.name.
	serviceName = "wayfindr"

	// cardinalityLimit caps the series one instrument keeps per collection;
	// past it, new label sets land in one overflow series
	// (otel.metric.overflow=true). Connectors are tens; tools per connector
	// at the detailed tier are the risk.
	cardinalityLimit = 2000
)

// Instrument names. They use the wayfindr. prefix with dots; a Prometheus
// backend shows them with underscores after translation.
const (
	nameCalls       = "wayfindr.calls"
	nameDuration    = "wayfindr.call.duration"
	nameErrors      = "wayfindr.call.errors"
	nameState       = "wayfindr.connector.state"
	nameTransitions = "wayfindr.connector.state.transitions"
	nameBuild       = "wayfindr.build"

	nameSearches      = "wayfindr.searches"
	nameSearchTime    = "wayfindr.search.duration"
	nameSearchResults = "wayfindr.search.results"
	nameEmbedTime     = "wayfindr.search.embed.duration"
	nameEmbedErrors   = "wayfindr.search.embed.errors"
	nameSyncs         = "wayfindr.catalog.syncs"
	nameSyncTime      = "wayfindr.catalog.sync.duration"
	nameCatalogTools  = "wayfindr.catalog.tools"
	namePending       = "wayfindr.catalog.embed.pending"
	nameRefreshes     = "wayfindr.token.refreshes"

	nameWarnings  = "wayfindr.health.warnings"
	nameQueue     = "wayfindr.calllog.queue"
	nameDropped   = "wayfindr.calllog.dropped"
	nameWriteTime = "wayfindr.calllog.write.duration"

	// noMode is the mode label of a search that has none (the names kind).
	noMode = "none"

	// pendingBound caps how long the pending-embeddings gauge may take to
	// read, so a slow store never stalls a collection.
	pendingBound = 2 * time.Second
)

// durationBuckets are wayfindr.call.duration's explicit bucket edges in
// seconds: from a fast call's few milliseconds up to 300s. A call's
// duration includes connecting, and a connector's timeout is 120s unless
// it sets a longer one.
func durationBuckets() []float64 {
	return []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300}
}

// searchBuckets are the explicit bucket edges, in seconds, of
// wayfindr.search.duration, wayfindr.search.embed.duration, and
// wayfindr.calllog.write.duration: a lexical search or a call-log write
// takes milliseconds, a cache-missing query embedding a provider's round
// trip.
func searchBuckets() []float64 {
	return []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}
}

// resultBuckets are wayfindr.search.results' bucket edges, in tools.
func resultBuckets() []float64 {
	return []float64{0, 1, 2, 5, 10, 20, 50, 100}
}

// Build is the running binary's identity, the wayfindr.build gauge's labels.
type Build struct {
	Version string
	Commit  string
	// Store is the storage driver (sqlite, postgres).
	Store string
}

// ConnectorState is one connector's current lifecycle state, as
// Options.States reports it.
type ConnectorState struct {
	Connector string
	State     string
}

// Call is one recorded call_tool call. daemon builds it from store.Call with
// connector and tool already reduced to known names.
type Call struct {
	Connector string
	Tool      string
	// Token is the client token's name, the verified caller.
	Token string
	// Result is the call's outcome (ok, error, rejected, …).
	Result string
	// ErrorKind is the error's Kind; empty when the call did not fail.
	ErrorKind string
	// Duration is the upstream time; nil when the call never reached the
	// upstream (rejected), so no duration is recorded.
	Duration *time.Duration
}

// Search is one finished search_tools call (or the names kind, which lists
// tool names). daemon converts the gateway's outcome into it.
type Search struct {
	// Kind is the search's kind (search, names).
	Kind string
	// Token is the client token's name, the verified caller.
	Token string
	// Mode is the embedding mode of the search (off, on, failed); empty
	// when it has none, which is counted as "none".
	Mode    string
	Results int
	// Duration is the whole search; EmbedDuration the provider's share of
	// it on a cache miss, zero otherwise.
	Duration      time.Duration
	EmbedDuration time.Duration
	// EmbedClass is why the query embedding failed (timeout, provider);
	// empty when it did not.
	EmbedClass string
	// Err is true when the search failed.
	Err bool
}

// Sync is one finished catalog sync of a connector.
type Sync struct {
	// Connector is a configured connector's name, or "unknown".
	Connector string
	Duration  time.Duration
	// Err is true when the sync failed.
	Err bool
}

// Warning is one active connector warning, as Options.Warnings reports it.
type Warning struct {
	Connector string
	// Code names what the warning predicts (no_refresh, stuck, ...).
	Code string
}

// Options configures a Sink.
type Options struct {
	// Endpoint is the collector's OTLP/HTTP base URL (http or https);
	// metrics go to <Endpoint>/v1/metrics. It must not carry credentials in
	// its userinfo or query: those go in Headers.
	Endpoint string
	// Headers are sent with every export, already resolved by daemon.
	Headers map[string]string
	// Interval is the export period; Timeout bounds one export. Zero means
	// config.DefaultMetricsInterval and config.DefaultMetricsTimeout.
	Interval time.Duration
	Timeout  time.Duration
	// Detail picks the label tier; MetricsDetailed adds the tool label.
	// Anything else is the core tier.
	Detail config.MetricsDetail
	Build  Build
	Logger zerolog.Logger

	// States returns every connector's current state, read at collection
	// time. Nil means the state gauge is not observed.
	States func() []ConnectorState
	// StateNames are the states a connector can be in. The state gauge
	// observes, for each connector States returns, 1 for its current state
	// and 0 for each other name here, so a backend sees a state end.
	StateNames []string

	// Tools returns the last synced tool count of each configured
	// connector, read at collection time. Nil means the catalog tools gauge
	// is not observed; a connector the map lacks has no series.
	Tools func() map[string]int
	// Pending returns how many catalog entries still lack an embedding by
	// the current model, read at collection time. It returns false when the
	// count is not observable now (no embedder, or the read failed), and the
	// gauge then has no point. Nil means the gauge is not observed. Its
	// context is bounded by half of Timeout, at most two seconds, and a
	// collection stops waiting for Pending at that bound.
	Pending func(ctx context.Context) (int64, bool)

	// Warnings returns the connector warnings active as of the last health
	// check, read at collection time; false means no check has run yet, and
	// the warnings gauge then has no points. The warnings gauge observes,
	// for each connector Warnings names or States returns, 1 for each of its
	// active codes and 0 for each other code in WarningCodes, so a backend
	// sees a cleared warning end. Nil means the gauge is not observed.
	Warnings func() ([]Warning, bool)
	// WarningCodes are the codes a warning can have. A code not among them
	// is still observed, as 1.
	WarningCodes []string
	// Queue returns how many calls wait in the call log's queue, read at
	// collection time. Nil means the queue gauge is not observed.
	Queue func() int

	// Redact masks a failed export's error before it is logged: the
	// collector's response body, which the error quotes, may echo the
	// request's headers. The zero Values masks nothing.
	Redact redact.Values

	// Reader, when set, replaces the periodic OTLP reader, and Endpoint,
	// Headers, Interval, and Redact are then unused, and Timeout only
	// bounds Pending. Tests pass a sdkmetric.ManualReader.
	Reader sdkmetric.Reader
}

// Sink records operator metrics. A nil *Sink is valid: every method is a
// no-op, so daemon holds nil while metrics are off. Its methods are safe for
// concurrent use.
type Sink struct {
	provider *sdkmetric.MeterProvider
	detailed bool

	calls       metric.Int64Counter
	duration    metric.Float64Histogram
	errors      metric.Int64Counter
	transitions metric.Int64Counter

	searches    metric.Int64Counter
	searchTime  metric.Float64Histogram
	searchHits  metric.Int64Histogram
	embedTime   metric.Float64Histogram
	embedErrors metric.Int64Counter
	syncs       metric.Int64Counter
	syncTime    metric.Float64Histogram
	refreshes   metric.Int64Counter

	dropped   metric.Int64Counter
	writeTime metric.Float64Histogram

	// reading is set while a pending-embedding read runs, so a read that
	// outlives its bound is not joined by another each collection.
	reading atomic.Bool

	shutdown sync.Once
}

// Silence OTel's global logger and error handler. OTel's internals report
// through them whatever provider is used: otlpmetrichttp.New parses
// OTEL_EXPORTER_OTLP_HEADERS on every build and logs a malformed pair raw,
// its value included, through the global logger (stdr, on stderr), and the
// SDK hands a failed collection to the global error handler (the log
// package, on stderr). Neither goes through the daemon's logger or its
// redaction.
//
// This is the State exception for library switches (CODING_STANDARDS.md):
// the state is OTel's, not ours, OTel offers no per-provider logger, and
// we only silence it. The package still never sets the global
// MeterProvider. Nothing the operator needs is lost: a failed export is
// logged by loggingExporter through the daemon's logger, masked.
func init() {
	otel.SetLogger(logr.Discard())
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(error) {}))
}

// New builds a Sink with its own MeterProvider: the periodic OTLP/HTTP
// reader (or Options.Reader), a fresh service.instance.id, the wayfindr.*
// instruments, and the Go runtime metrics. It does no I/O; the first export
// happens one Interval later.
func New(opts Options) (*Sink, error) {
	res := newResource(opts.Build.Version)
	reader := opts.Reader

	if reader == nil {
		r, err := newPeriodicReader(opts, res)

		if err != nil {
			return nil, err
		}

		reader = r
	}

	provider := sdkmetric.NewMeterProvider(
		sdkmetric.WithResource(res),
		sdkmetric.WithReader(reader),
		sdkmetric.WithView(bucketViews()...),
		sdkmetric.WithCardinalityLimit(cardinalityLimit),
		// No exemplars, whatever OTEL_METRICS_EXEMPLAR_FILTER says: they
		// would add the raw measurements and their times to each point.
		sdkmetric.WithExemplarFilter(exemplar.AlwaysOffFilter),
	)

	s, err := register(provider, opts)

	if err != nil {
		// Stop the reader's goroutine; nothing was recorded yet.
		_ = provider.Shutdown(canceled())

		return nil, err
	}

	return s, nil
}

// canceled returns a context that is already canceled. The SDK's pipeline
// refuses to collect under one (it checks ctx.Err() first), so a periodic
// reader shut down with it exports nothing.
func canceled() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	return ctx
}

// register creates the instruments and callbacks on provider, and starts
// the runtime instrumentation on it.
func register(provider *sdkmetric.MeterProvider, opts Options) (*Sink, error) {
	meter := provider.Meter(scopeName)
	s := &Sink{provider: provider, detailed: opts.Detail == config.MetricsDetailed}

	var err error

	s.calls, err = meter.Int64Counter(nameCalls,
		metric.WithUnit("{call}"),
		metric.WithDescription("call_tool calls, by connector, token, and result (and tool at the detailed tier)"))

	if err != nil {
		return nil, fmt.Errorf("create %s: %w", nameCalls, err)
	}

	s.duration, err = meter.Float64Histogram(nameDuration,
		metric.WithUnit("s"),
		metric.WithDescription("upstream time of call_tool calls that reached the upstream, by connector (and tool at the detailed tier)"))

	if err != nil {
		return nil, fmt.Errorf("create %s: %w", nameDuration, err)
	}

	s.errors, err = meter.Int64Counter(nameErrors,
		metric.WithUnit("{error}"),
		metric.WithDescription("failed call_tool calls, by connector and error kind"))

	if err != nil {
		return nil, fmt.Errorf("create %s: %w", nameErrors, err)
	}

	s.transitions, err = meter.Int64Counter(nameTransitions,
		metric.WithUnit("{transition}"),
		metric.WithDescription("connector state changes, by connector, from state, and to state"))

	if err != nil {
		return nil, fmt.Errorf("create %s: %w", nameTransitions, err)
	}

	s.searches, err = meter.Int64Counter(nameSearches,
		metric.WithUnit("{search}"),
		metric.WithDescription("search_tools searches, by token, kind, embedding mode, and result"))

	if err != nil {
		return nil, fmt.Errorf("create %s: %w", nameSearches, err)
	}

	s.searchTime, err = meter.Float64Histogram(nameSearchTime,
		metric.WithUnit("s"),
		metric.WithDescription("time of search_tools searches, by kind"))

	if err != nil {
		return nil, fmt.Errorf("create %s: %w", nameSearchTime, err)
	}

	s.searchHits, err = meter.Int64Histogram(nameSearchResults,
		metric.WithUnit("{tool}"),
		metric.WithDescription("tools a search returned"))

	if err != nil {
		return nil, fmt.Errorf("create %s: %w", nameSearchResults, err)
	}

	s.embedTime, err = meter.Float64Histogram(nameEmbedTime,
		metric.WithUnit("s"),
		metric.WithDescription("embedding provider time of searches whose query was not cached"))

	if err != nil {
		return nil, fmt.Errorf("create %s: %w", nameEmbedTime, err)
	}

	s.embedErrors, err = meter.Int64Counter(nameEmbedErrors,
		metric.WithUnit("{error}"),
		metric.WithDescription("failed query embeddings, by class"))

	if err != nil {
		return nil, fmt.Errorf("create %s: %w", nameEmbedErrors, err)
	}

	s.syncs, err = meter.Int64Counter(nameSyncs,
		metric.WithUnit("{sync}"),
		metric.WithDescription("catalog syncs, by connector and result"))

	if err != nil {
		return nil, fmt.Errorf("create %s: %w", nameSyncs, err)
	}

	s.syncTime, err = meter.Float64Histogram(nameSyncTime,
		metric.WithUnit("s"),
		metric.WithDescription("time of catalog syncs, by connector"))

	if err != nil {
		return nil, fmt.Errorf("create %s: %w", nameSyncTime, err)
	}

	s.refreshes, err = meter.Int64Counter(nameRefreshes,
		metric.WithUnit("{refresh}"),
		metric.WithDescription("OAuth token refreshes, by connector and outcome"))

	if err != nil {
		return nil, fmt.Errorf("create %s: %w", nameRefreshes, err)
	}

	s.dropped, err = meter.Int64Counter(nameDropped,
		metric.WithUnit("{call}"),
		metric.WithDescription("calls not written to the call log because its queue was full"))

	if err != nil {
		return nil, fmt.Errorf("create %s: %w", nameDropped, err)
	}

	s.writeTime, err = meter.Float64Histogram(nameWriteTime,
		metric.WithUnit("s"),
		metric.WithDescription("time of call-log store writes, by result"))

	if err != nil {
		return nil, fmt.Errorf("create %s: %w", nameWriteTime, err)
	}

	queue := opts.Queue

	_, err = meter.Int64ObservableGauge(nameQueue,
		metric.WithUnit("{call}"),
		metric.WithDescription("calls waiting in the call log's queue"),
		metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
			if queue != nil {
				o.Observe(int64(queue()))
			}

			return nil
		}))

	if err != nil {
		return nil, fmt.Errorf("create %s: %w", nameQueue, err)
	}

	tools := opts.Tools

	_, err = meter.Int64ObservableGauge(nameCatalogTools,
		metric.WithDescription("tools in each configured connector's catalog, as of its last successful sync"),
		metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
			if tools == nil {
				return nil
			}

			for connector, n := range tools() {
				o.Observe(int64(n), metric.WithAttributes(label("connector", connector)))
			}

			return nil
		}))

	if err != nil {
		return nil, fmt.Errorf("create %s: %w", nameCatalogTools, err)
	}

	pending, bound := opts.Pending, pendingBound

	if opts.Timeout > 0 && opts.Timeout/2 < bound {
		bound = opts.Timeout / 2
	}

	_, err = meter.Int64ObservableGauge(namePending,
		metric.WithDescription("catalog entries without an embedding by the current model"),
		metric.WithInt64Callback(func(ctx context.Context, o metric.Int64Observer) error {
			if pending == nil {
				return nil
			}

			if n, ok := readPending(ctx, &s.reading, pending, bound); ok {
				o.Observe(n)
			}

			return nil
		}))

	if err != nil {
		return nil, fmt.Errorf("create %s: %w", namePending, err)
	}

	states, names := opts.States, slices.Clone(opts.StateNames)

	// No unit on the gauges: "1" would make a Prometheus backend add a
	// _ratio suffix, and neither is a ratio.
	_, err = meter.Int64ObservableGauge(nameState,
		metric.WithDescription("1 for each connector's current state, 0 for each of its other states"),
		metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
			if states == nil {
				return nil
			}

			for _, st := range states() {
				observeState(o, st, names)
			}

			return nil
		}))

	if err != nil {
		return nil, fmt.Errorf("create %s: %w", nameState, err)
	}

	warnings, codes := opts.Warnings, slices.Clone(opts.WarningCodes)

	_, err = meter.Int64ObservableGauge(nameWarnings,
		metric.WithDescription("1 for each active warning of a connector, 0 for each of its other warning codes"),
		metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
			if warnings == nil {
				return nil
			}

			active, ok := warnings()

			if !ok {
				return nil
			}

			var connectors []ConnectorState

			if states != nil {
				connectors = states()
			}

			observeWarnings(o, active, connectors, codes)

			return nil
		}))

	if err != nil {
		return nil, fmt.Errorf("create %s: %w", nameWarnings, err)
	}

	build := metric.WithAttributeSet(attribute.NewSet(
		label("version", opts.Build.Version),
		label("commit", opts.Build.Commit),
		label("store", opts.Build.Store),
	))

	_, err = meter.Int64ObservableGauge(nameBuild,
		metric.WithDescription("constant 1, labeled with the running build's version, commit, and storage driver"),
		metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
			o.Observe(1, build)

			return nil
		}))

	if err != nil {
		return nil, fmt.Errorf("create %s: %w", nameBuild, err)
	}

	if err := runtime.Start(runtime.WithMeterProvider(provider)); err != nil {
		return nil, fmt.Errorf("start runtime metrics: %w", err)
	}

	return s, nil
}

// observeState observes st's connector once per state: 1 for st.State, 0
// for each other of names. A state not among names is still observed, as 1.
func observeState(o metric.Int64Observer, st ConnectorState, names []string) {
	connector := label("connector", st.Connector)

	for _, name := range names {
		var v int64

		if name == st.State {
			v = 1
		}

		o.Observe(v, metric.WithAttributes(connector, label("state", name)))
	}

	if !slices.Contains(names, st.State) {
		o.Observe(1, metric.WithAttributes(connector, label("state", st.State)))
	}
}

// observeWarnings observes, for each connector among active and
// connectors, 1 for each of its active codes and 0 for each other of codes.
// A code not among codes is still observed, as 1.
func observeWarnings(o metric.Int64Observer, active []Warning, connectors []ConnectorState, codes []string) {
	byConnector := map[string]map[string]bool{}

	for _, c := range connectors {
		byConnector[c.Connector] = map[string]bool{}
	}

	for _, w := range active {
		if byConnector[w.Connector] == nil {
			byConnector[w.Connector] = map[string]bool{}
		}

		byConnector[w.Connector][w.Code] = true
	}

	for _, connector := range slices.Sorted(maps.Keys(byConnector)) {
		attr := label("connector", connector)
		on := byConnector[connector]

		for _, code := range codes {
			var v int64

			if on[code] {
				v = 1
			}

			o.Observe(v, metric.WithAttributes(attr, label("code", code)))
		}

		for _, code := range slices.Sorted(maps.Keys(on)) {
			if !slices.Contains(codes, code) {
				o.Observe(1, metric.WithAttributes(attr, label("code", code)))
			}
		}
	}
}

// readPending runs pending under a context bounded by bound, and gives up
// waiting for it then: a read that ignores its context must not stall the
// collection. The goroutine of a read that never returns lives until it
// does; its result is dropped. While a read is still running, in flight is
// set and readPending starts no other: it reports false at once, so a
// collection skips the observation and at most one read is ever outstanding.
func readPending(ctx context.Context, inFlight *atomic.Bool, pending func(context.Context) (int64, bool), bound time.Duration) (int64, bool) {
	if !inFlight.CompareAndSwap(false, true) {
		return 0, false
	}

	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()

	type result struct {
		n  int64
		ok bool
	}

	done := make(chan result, 1)

	go func() {
		defer inFlight.Store(false)

		n, ok := pending(ctx)
		done <- result{n, ok}
	}()

	select {
	case r := <-done:
		return r.n, r.ok
	case <-ctx.Done():
		return 0, false
	}
}

// bucketViews give each histogram its bucket edges.
func bucketViews() []sdkmetric.View {
	edges := map[string][]float64{
		nameDuration:      durationBuckets(),
		nameSearchTime:    searchBuckets(),
		nameEmbedTime:     searchBuckets(),
		nameSearchResults: resultBuckets(),
		nameSyncTime:      durationBuckets(),
		nameWriteTime:     searchBuckets(),
	}

	views := make([]sdkmetric.View, 0, len(edges))

	for _, name := range slices.Sorted(maps.Keys(edges)) {
		views = append(views, sdkmetric.NewView(
			sdkmetric.Instrument{Name: name},
			sdkmetric.Stream{Aggregation: sdkmetric.AggregationExplicitBucketHistogram{Boundaries: edges[name]}},
		))
	}

	return views
}

// newResource names the service. The MeterProvider merges
// OTEL_RESOURCE_ATTRIBUTES and OTEL_SERVICE_NAME into it, so the OTLP
// exporter sends this resource in place of the provider's: only the
// attributes set here leave the process, never the host's or the process's.
func newResource(version string) *resource.Resource {
	attrs := []attribute.KeyValue{
		semconv.ServiceName(serviceName),
		semconv.ServiceInstanceID(instanceID()),
	}

	if version != "" {
		attrs = append(attrs, semconv.ServiceVersion(version))
	}

	return resource.NewWithAttributes(semconv.SchemaURL, attrs...)
}

// instanceID is a random (version 4) UUID, new for each Sink, so a backend
// can tell the counters restarted.
func instanceID() string {
	var b [16]byte

	_, _ = rand.Read(b[:]) // never fails (crypto/rand, Go 1.24+)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80

	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// Call records one call: always wayfindr.calls, the duration when it has
// one, and wayfindr.call.errors when ErrorKind is set.
func (s *Sink) Call(c Call) {
	if s == nil {
		return
	}

	ctx := context.Background()
	connector := label("connector", c.Connector)
	tool := label("tool", c.Tool)

	callAttrs := []attribute.KeyValue{
		connector,
		label("token", c.Token),
		label("result", c.Result),
	}
	durationAttrs := []attribute.KeyValue{connector}

	if s.detailed {
		callAttrs = append(callAttrs, tool)
		durationAttrs = append(durationAttrs, tool)
	}

	s.calls.Add(ctx, 1, metric.WithAttributes(callAttrs...))

	if c.Duration != nil {
		s.duration.Record(ctx, c.Duration.Seconds(), metric.WithAttributes(durationAttrs...))
	}

	if c.ErrorKind != "" {
		s.errors.Add(ctx, 1, metric.WithAttributes(connector, label("error_kind", c.ErrorKind)))
	}
}

// Transition counts one connector state change.
func (s *Sink) Transition(connector, from, to string) {
	if s == nil {
		return
	}

	s.transitions.Add(context.Background(), 1, metric.WithAttributes(
		label("connector", connector),
		label("from", from),
		label("to", to),
	))
}

// Searched records one finished search: always wayfindr.searches and its
// duration and, unless it failed, result count, the provider's embedding time when there was
// some, and wayfindr.search.embed.errors when EmbedClass is set.
func (s *Sink) Searched(sr Search) {
	if s == nil {
		return
	}

	ctx := context.Background()
	mode := sr.Mode

	if mode == "" {
		mode = noMode
	}

	s.searches.Add(ctx, 1, metric.WithAttributes(
		label("token", sr.Token),
		label("kind", sr.Kind),
		label("mode", mode),
		label("result", resultLabel(sr.Err)),
	))
	s.searchTime.Record(ctx, sr.Duration.Seconds(), metric.WithAttributes(label("kind", sr.Kind)))

	// A failed search has no result count to record; a names lookup that
	// found none is a real zero.
	if !sr.Err {
		s.searchHits.Record(ctx, int64(sr.Results))
	}

	if sr.EmbedDuration > 0 {
		s.embedTime.Record(ctx, sr.EmbedDuration.Seconds())
	}

	if sr.EmbedClass != "" {
		s.embedErrors.Add(ctx, 1, metric.WithAttributes(label("class", sr.EmbedClass)))
	}
}

// Synced records one finished catalog sync.
func (s *Sink) Synced(y Sync) {
	if s == nil {
		return
	}

	ctx := context.Background()
	connector := label("connector", y.Connector)

	s.syncs.Add(ctx, 1, metric.WithAttributes(connector, label("result", resultLabel(y.Err))))
	s.syncTime.Record(ctx, y.Duration.Seconds(), metric.WithAttributes(connector))
}

// Refreshed counts one OAuth token refresh of connector and how it ended
// (ok, replaced, failed, lost).
func (s *Sink) Refreshed(connector, outcome string) {
	if s == nil {
		return
	}

	s.refreshes.Add(context.Background(), 1, metric.WithAttributes(
		label("connector", connector),
		label("outcome", outcome),
	))
}

// CallLogDropped counts one call the call log dropped because its queue was
// full.
func (s *Sink) CallLogDropped() {
	if s == nil {
		return
	}

	s.dropped.Add(context.Background(), 1)
}

// CallLogWrite records the time of one call-log store write and how it
// ended.
func (s *Sink) CallLogWrite(d time.Duration, failed bool) {
	if s == nil {
		return
	}

	s.writeTime.Record(context.Background(), d.Seconds(), metric.WithAttributes(label("result", resultLabel(failed))))
}

// resultLabel is the result label of an outcome that either failed or did
// not: error or ok.
func resultLabel(failed bool) string {
	if failed {
		return "error"
	}

	return "ok"
}

// label is a string label whose value is valid UTF-8, each run of invalid
// bytes replaced by U+FFFD. The OTLP protobuf encoding refuses invalid UTF-8
// in a string, and a counter's series outlives the call that made it, so
// one bad value would fail every later export of the Sink.
func label(key, value string) attribute.KeyValue {
	return attribute.String(key, strings.ToValidUTF8(value, "\uFFFD"))
}

// Shutdown stops the Sink, bounded by ctx. Shutting the periodic reader down
// collects and exports one last time, so what was recorded since the last
// interval is flushed first; a failed flush is logged, like any export. A
// second call, or one after Discard, does nothing and returns nil.
func (s *Sink) Shutdown(ctx context.Context) error {
	if s == nil {
		return nil
	}

	var err error

	s.shutdown.Do(func() {
		if e := s.provider.Shutdown(ctx); e != nil {
			err = fmt.Errorf("shut down metrics: %w", e)
		}
	})

	return err
}

// Discard stops the Sink without the final export Shutdown makes: what was
// recorded since the last interval is dropped, and an export in flight is
// canceled. The daemon discards a Sink whose endpoint or headers are no
// longer the operator's, so nothing more reaches the old endpoint. It
// returns once the reader has stopped; a later Shutdown or Discard does
// nothing.
func (s *Sink) Discard() {
	if s == nil {
		return
	}

	s.shutdown.Do(func() {
		// A canceled context stops the reader without its final
		// collection and export. The only error is the cancellation.
		_ = s.provider.Shutdown(canceled())
	})
}

// httpClient is the client the exporter sends with: it never follows a
// redirect (a redirect is a failed export, never a second POST of the
// metrics elsewhere), and timeout bounds each request. It uses the default
// transport, so HTTPS_PROXY applies.
func httpClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
