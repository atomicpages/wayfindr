package daemon

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/auth"
	"github.com/atomicpages/wayfindr/internal/catalog"
	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/gateway"
	"github.com/atomicpages/wayfindr/internal/metrics"
	"github.com/atomicpages/wayfindr/internal/redact"
	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// unknownLabel replaces a label value the daemon can't vouch for: a
// connector the running config doesn't name, a tool of a call that never
// reached its upstream, a call with no token name, and the state a
// connector was in before its first transition (ADR 0025).
const unknownLabel = "unknown"

// operatorMetrics is the daemon's side of operator metrics (ADR 0025, design
// §7.8 step 13). It owns the running metrics.Sink, which is nil while
// [metrics] is off, and rebuilds it when the resolved [metrics] options
// change: on a reload, and on a secret set that a header refers to. It
// turns the gateway's calls and the manager's state changes into the sink's
// events, keeping each connector's last state to give a transition its
// from.
type operatorMetrics struct {
	log      zerolog.Logger
	resolver config.Resolver
	build    metrics.Build
	// states is the manager's Status, as the state gauge reads it.
	states func() []metrics.ConnectorState
	// pending is the pending-embeddings gauge's read; nil reports none.
	pending func(ctx context.Context) (int64, bool)
	// warnings is the last health check's active warnings; false before
	// the first check.
	warnings func() ([]warningKey, bool)
	// queue is the call log's queue length.
	queue func() int
	// configured reports whether the running config names a connector.
	configured func(name string) bool
	// testOptions, when set, adjusts each Sink's options before it is
	// built; tests set Reader, so no Sink exports.
	testOptions func(metrics.Options) metrics.Options

	// sink is the running Sink; nil while metrics are off. Recording reads
	// it without a lock.
	sink atomic.Pointer[metrics.Sink]

	// mu serializes the builds: a reload's apply and a secret set's, which
	// takes only this lock, so it never waits for a reload's connects.
	mu sync.Mutex
	// cfg is the [metrics] table last applied.
	cfg config.Metrics
	// running is what the running Sink was built from; nil with no Sink.
	running *sinkSettings
	// closed is set by shutdown; no build follows it.
	closed bool
	// flushes are the replaced Sinks still flushing in the background, each
	// with the settings it was built from and the cancel of its flush: a
	// rebuild cancels one whose endpoint or headers the new settings no
	// longer keep, and shutdown cancels them all once its budget ends. A
	// flush's entry goes when it is canceled or its goroutine ends.
	flushes map[*metrics.Sink]backgroundFlush
	// flushing tracks the goroutines of flushes; shutdown waits for them.
	flushing sync.WaitGroup

	// stateMu guards last.
	stateMu sync.Mutex
	// last is each configured connector's last state, the next
	// transition's from.
	last map[string]string

	// toolsMu guards tools.
	toolsMu sync.Mutex
	// tools is each connector's tool count as of its last successful sync,
	// written on the sync goroutines and read by the Sink's export
	// goroutine. It holds only configured connectors: a sync of any other
	// is not recorded, and a removal drops the entry.
	tools map[string]int
}

// backgroundFlush is one replaced Sink's flush, running in the background.
type backgroundFlush struct {
	// settings are what the Sink was built from: where its flush sends.
	settings *sinkSettings
	cancel   context.CancelFunc
}

// sinkSettings are the resolved [metrics] options a Sink is built from.
// Two equal settings make the same Sink, so a reload keeps it.
type sinkSettings struct {
	endpoint string
	headers  map[string]string
	interval time.Duration
	timeout  time.Duration
	detail   config.MetricsDetail
	// mask masks the headers' resolved values in a failed export's error.
	mask redact.Values
}

func (s *sinkSettings) equal(o *sinkSettings) bool {
	if s == nil || o == nil {
		return s == o
	}

	return s.endpoint == o.endpoint && maps.Equal(s.headers, o.headers) &&
		s.interval == o.interval && s.timeout == o.timeout && s.detail == o.detail
}

// sameDestination reports whether a Sink built from want sends where one
// built from s does, with the same header values; false when want is nil.
func (s *sinkSettings) sameDestination(want *sinkSettings) bool {
	return want != nil && want.endpoint == s.endpoint && maps.Equal(want.headers, s.headers)
}

// apply makes m, the [metrics] table of the config being applied, the one
// the Sink follows, and rebuilds the Sink if its resolved options changed.
func (m *operatorMetrics) apply(ctx context.Context, cfg config.Metrics) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return
	}

	m.cfg = cfg
	m.rebuild(ctx)
}

// secretSet rebuilds the Sink after the stored secret called name was set,
// when a running [metrics] header refers to it, so the exporter sends the
// new value without a reload (as embeddingSecretSet does for [embedding]).
// A set of any other secret does nothing here.
func (m *operatorMetrics) secretSet(ctx context.Context, name string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed || !m.cfg.Enabled || !slices.Contains(m.cfg.Secrets(), name) {
		return
	}

	m.log.Info().Str("secret", name).Msg("metrics header secret set; rebuilding the metrics exporter")
	// ctx is the admin request's; once the secret is stored, the rebuild
	// must not fail because the client gave up.
	m.rebuild(context.WithoutCancel(ctx))
}

// rebuild resolves m.cfg and, when the result differs from the running
// Sink's, builds a new Sink, cancels the background flushes it doesn't keep
// the endpoint and headers of (see cancelFlushes), swaps it in, and stops
// the old one (see retire). A header that can't be resolved leaves no Sink:
// metrics are never exported without the operator's auth headers. The
// caller holds m.mu.
func (m *operatorMetrics) rebuild(ctx context.Context) {
	want := m.resolve(ctx)

	// Every background flush sends where the running Sink does: retire
	// starts one only then, and each rebuild that moves the running Sink
	// cancels the rest. So settings equal to the running ones keep them all.
	if want.equal(m.running) {
		return
	}

	var next *metrics.Sink

	if want != nil {
		s, err := metrics.New(m.options(want))

		if err != nil {
			m.log.Error().Err(want.mask.Err(err)).Msg("metrics exporter not built; metrics are off")

			want = nil
		} else {
			next = s
			m.log.Info().Str("endpoint", redact.URL(want.endpoint)).Str("detail", string(want.detail)).
				Dur("interval", want.interval).Msg("metrics export on")
		}
	}

	m.cancelFlushes(want)

	old, oldSettings := m.sink.Swap(next), m.running
	m.running = want

	if old == nil {
		return
	}

	if next == nil {
		m.log.Info().Msg("metrics export off")
	}

	m.retire(ctx, old, oldSettings, want)
}

// retire stops old, the Sink built from was, now that want (nil when
// metrics are off) replaces it. Its last flush would send to was's
// endpoint with was's headers, so it flushes only when want keeps both:
// turning metrics off, or moving them to another endpoint or credential,
// sends nothing more to the old one, and what old recorded since its last
// export is dropped. A flush runs in the background, bounded by was's
// timeout; the reload or secret set does not wait for it. A later rebuild
// that no longer keeps was's endpoint and headers cancels it (see
// cancelFlushes), and so does shutdown once its budget ends. The caller
// holds m.mu.
func (m *operatorMetrics) retire(ctx context.Context, old *metrics.Sink, was, want *sinkSettings) {
	if !was.sameDestination(want) {
		old.Discard()

		return
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), was.timeout)

	m.flushes[old] = backgroundFlush{settings: was, cancel: cancel}

	m.flushing.Go(func() {
		defer cancel()

		// A canceled flush was canceled on purpose, and its canceller logs
		// why; a timeout or a failed export is worth a warning.
		if err := old.Shutdown(ctx); err != nil && !errors.Is(ctx.Err(), context.Canceled) {
			m.log.Warn().Err(err).Msg("metrics flush of the replaced exporter")
		}

		m.mu.Lock()
		delete(m.flushes, old)
		m.mu.Unlock()
	})
}

// cancelFlushes cancels each background flush whose endpoint or headers
// want (nil when metrics are off) does not keep, so its final export never
// reaches the old endpoint or carries the old headers: canceling the
// context of Sink.Shutdown stops the SDK from collecting under it, and
// aborts an export already sending. What that Sink recorded since its last
// export is dropped, as with Discard. The entry goes at once, so neither a
// later rebuild nor shutdown counts it again; the goroutine returns once
// the export's request has. The caller holds m.mu.
func (m *operatorMetrics) cancelFlushes(want *sinkSettings) {
	n := 0

	for s, f := range m.flushes {
		if !f.settings.sameDestination(want) {
			f.cancel()
			delete(m.flushes, s)
			n++
		}
	}

	if n > 0 {
		m.log.Info().Int("flushes", n).Msg("metrics flush of a replaced exporter canceled; its endpoint or headers changed")
	}
}

// resolve returns the settings m.cfg asks for, with the mask of the values
// its headers resolved to; nil when metrics are off or a header can't be
// resolved, which is logged naming the header, never its value.
func (m *operatorMetrics) resolve(ctx context.Context) *sinkSettings {
	cfg := m.cfg

	if !cfg.Enabled {
		return nil
	}

	headers := make(map[string]string, len(cfg.Headers))
	var used []config.Resolved

	for _, k := range slices.Sorted(maps.Keys(cfg.Headers)) {
		v, refs, err := cfg.Headers[k].ResolveRefs(ctx, m.resolver)

		if err != nil {
			m.log.Error().Str("header", k).Err(err).Msg("metrics header unresolved; metrics are off")

			return nil
		}

		headers[k] = v
		used = append(used, refs...)
	}

	return &sinkSettings{
		endpoint: cfg.Endpoint,
		headers:  headers,
		interval: cfg.Interval.Duration,
		timeout:  cfg.Timeout.Duration,
		detail:   cfg.Detail,
		mask:     config.Mask(used),
	}
}

// options are the metrics.Options of a Sink built from s.
func (m *operatorMetrics) options(s *sinkSettings) metrics.Options {
	o := metrics.Options{
		Endpoint:     s.endpoint,
		Headers:      s.headers,
		Interval:     s.interval,
		Timeout:      s.timeout,
		Detail:       s.detail,
		Build:        m.build,
		Logger:       m.log,
		States:       m.states,
		Tools:        m.toolCounts,
		Pending:      m.pending,
		Warnings:     m.activeWarnings,
		Queue:        m.queue,
		StateNames:   stateNames(),
		WarningCodes: warningCodes(),
		Redact:       s.mask,
	}

	if m.testOptions != nil {
		o = m.testOptions(o)
	}

	return o
}

// flush shuts s down, its last export bounded by timeout and by ctx.
func flush(ctx context.Context, s *metrics.Sink, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	return s.Shutdown(ctx)
}

// shutdown flushes the running Sink, bounded by its timeout and by ctx (the
// daemon's drain budget), then waits for the replaced ones still flushing,
// each bounded by its own timeout, until ctx ends: it then cancels them and
// waits for their goroutines, which return once their export's request
// has. It ends the builds: none runs after it returns.
func (m *operatorMetrics) shutdown(ctx context.Context) {
	m.mu.Lock()
	m.closed = true
	s, settings := m.sink.Swap(nil), m.running
	m.running = nil
	m.mu.Unlock()

	if s != nil {
		if err := flush(ctx, s, settings.timeout); err != nil {
			m.log.Warn().Err(err).Msg("metrics flush at shutdown")
		}
	}

	done := make(chan struct{})

	go func() {
		m.flushing.Wait()
		close(done)
	}()

	select {
	case <-done:
		return
	case <-ctx.Done():
	}

	m.mu.Lock()
	n := len(m.flushes)

	for _, f := range m.flushes {
		f.cancel()
	}

	m.mu.Unlock()

	if n > 0 {
		m.log.Warn().Int("flushes", n).Msg("metrics flushes of replaced exporters canceled at shutdown; the drain budget ran out")
	}

	<-done
}

// callLabels is one call as the operator metrics see it: the six fields of
// a store.Call they read, and nothing else of the row (ADR 0026). A row
// carries sealed payloads and fingerprints, and neither may reach the
// Sink, ciphertext included, so countedCalls builds this from the row and
// the Sink is never handed the row itself.
type callLabels struct {
	// Connector and Tool are as the agent wrote them.
	Connector string
	Tool      string
	// TokenName is the name of the client token the call authenticated
	// with; empty when unknown.
	TokenName string
	Result    store.CallResult
	// ErrorKind is the call's Kind; empty when the call did not fail.
	ErrorKind string
	// Duration is how long the upstream call took; nil when the call never
	// reached the upstream.
	Duration *time.Duration
}

// call records one call_tool call. It never blocks: the Sink only
// aggregates in memory, and the config lookup takes a short lock.
func (m *operatorMetrics) call(c callLabels) {
	s := m.sink.Load()

	if s == nil {
		return
	}

	s.Call(m.convert(c))
}

// convert turns c into the Sink's Call, reducing the names the agent wrote
// to ones the operator configured: a connector the running config doesn't
// name is unknown, and so is the tool of a call that never reached the
// upstream (no Duration), which the catalog never vouched for.
func (m *operatorMetrics) convert(c callLabels) metrics.Call {
	out := metrics.Call{
		Connector: m.connectorLabel(c.Connector),
		Tool:      unknownLabel,
		Token:     tokenLabel(c.TokenName),
		Result:    string(c.Result),
		ErrorKind: c.ErrorKind,
		Duration:  c.Duration,
	}

	if c.Duration != nil {
		out.Tool = c.Tool
	}

	return out
}

// stateChanged is the manager's OnStateChanged: it counts the transition
// from the connector's last state, unknown for its first. A connector the
// running config no longer names keeps no last state, so if it is added
// again its first transition is from unknown too. It returns at once:
// calls for different connectors may run concurrently, and those for one
// connector come in order.
func (m *operatorMetrics) stateChanged(connector string, s upstream.State) {
	to := string(s)

	m.stateMu.Lock()
	from, ok := m.last[connector]

	if !ok {
		from = unknownLabel
	}

	if m.configured(connector) {
		m.last[connector] = to
	} else {
		delete(m.last, connector)
	}

	m.stateMu.Unlock()

	m.sink.Load().Transition(connector, from, to)
}

// removed forgets the last state and the tool count of each removed
// connector.
func (m *operatorMetrics) removed(connectors []string) {
	m.stateMu.Lock()

	for _, c := range connectors {
		delete(m.last, c)
	}

	m.stateMu.Unlock()

	m.toolsMu.Lock()
	defer m.toolsMu.Unlock()

	for _, c := range connectors {
		delete(m.tools, c)
	}
}

// connectorLabel is name when the running config names that connector, and
// unknown otherwise: a connector name reaches a label only if the operator
// wrote it.
func (m *operatorMetrics) connectorLabel(name string) string {
	if m.configured(name) {
		return name
	}

	return unknownLabel
}

// tokenLabel is a call's or search's client token name, or unknown when the
// caller could not be told.
func tokenLabel(name string) string {
	if name == "" {
		return unknownLabel
	}

	return name
}

// searched records one search_tools outcome. The gateway's token is empty
// when it could not tell the caller.
func (m *operatorMetrics) searched(o gateway.SearchOutcome) {
	s := m.sink.Load()

	if s == nil {
		return
	}

	s.Searched(metrics.Search{
		Kind:          string(o.Kind),
		Token:         tokenLabel(o.Token),
		Mode:          string(o.Mode),
		Results:       o.Results,
		Duration:      o.Duration,
		EmbedDuration: o.EmbedDuration,
		EmbedClass:    string(o.EmbedClass),
		Err:           o.Err,
	})
}

// synced records one finished catalog sync, and on success the connector's
// tool count, which the tools gauge reads. A failed sync leaves the last
// count: the catalog still holds those tools. The count is kept whether or
// not a Sink is running, so a Sink built later starts from it.
func (m *operatorMetrics) synced(st catalog.SyncStats) {
	if !st.Err && m.configured(st.Connector) {
		m.toolsMu.Lock()
		m.tools[st.Connector] = st.Tools
		m.toolsMu.Unlock()
	}

	m.sink.Load().Synced(metrics.Sync{
		Connector: m.connectorLabel(st.Connector),
		Duration:  st.Duration,
		Err:       st.Err,
	})
}

// toolCounts is the tools gauge's read: a copy of the tool counts, without
// any connector the running config no longer names, which a sync that was
// still running when its connector was removed may have written back.
func (m *operatorMetrics) toolCounts() map[string]int {
	m.toolsMu.Lock()
	out := maps.Clone(m.tools)
	m.toolsMu.Unlock()

	for c := range out {
		if !m.configured(c) {
			delete(out, c)
		}
	}

	return out
}

// refreshed counts one OAuth token refresh.
func (m *operatorMetrics) refreshed(connector string, outcome auth.RefreshOutcome) {
	m.sink.Load().Refreshed(m.connectorLabel(connector), string(outcome))
}

// pendingEmbeddings is the pending-embeddings gauge's read: the entries of
// the user's catalog that the embedder's model has not embedded. It reports
// false when no embedder is configured (modelID is empty) and when the
// count can't be read, which is logged at debug: it runs every export
// interval.
func pendingEmbeddings(st store.Store, userID string, modelID func() string, log zerolog.Logger) func(context.Context) (int64, bool) {
	return func(ctx context.Context) (int64, bool) {
		model := modelID()

		if model == "" {
			return 0, false
		}

		n, err := st.CountPendingEmbeddings(ctx, userID, model)

		if err != nil {
			log.Debug().Err(err).Msg("pending embeddings not counted for metrics")

			return 0, false
		}

		return n, true
	}
}

// activeWarnings is the warnings gauge's read: the last health check's
// warnings of the connectors the running config still names (a check can
// predate a removal), and false before the first check.
func (m *operatorMetrics) activeWarnings() ([]metrics.Warning, bool) {
	if m.warnings == nil {
		return nil, false
	}

	keys, ok := m.warnings()

	if !ok {
		return nil, false
	}

	out := make([]metrics.Warning, 0, len(keys))

	for _, k := range keys {
		if m.configured(k.connector) {
			out = append(out, metrics.Warning{Connector: k.connector, Code: k.code})
		}
	}

	return out, true
}

// callDropped counts one call the call log dropped.
func (m *operatorMetrics) callDropped() { m.sink.Load().CallLogDropped() }

// callWritten records one call-log store write.
func (m *operatorMetrics) callWritten(d time.Duration, failed bool) {
	m.sink.Load().CallLogWrite(d, failed)
}

// warningCodes are the codes a warning can have, which the warnings gauge
// reports 0 or 1 for: the credential warnings of auth, the client
// certificate's, and upstream's stuck.
func warningCodes() []string {
	return []string{
		string(auth.WarningNoRefresh),
		string(auth.WarningRefreshExpiring),
		string(auth.WarningRegistrationExpiring),
		warningCertificateExpiring,
		upstream.WarningStuck,
	}
}

// stateNames are the states a connector can be in, which the state gauge
// reports 0 or 1 for.
func stateNames() []string {
	return []string{
		string(upstream.StateStarting),
		string(upstream.StateReady),
		string(upstream.StateNeedsAuth),
		string(upstream.StateAuthError),
		string(upstream.StateUnreachable),
	}
}

// connectorStates adapts the manager's Status to the state gauge. Status
// takes only short locks, never a connect's.
func connectorStates(status func() []upstream.ConnectorStatus) func() []metrics.ConnectorState {
	return func() []metrics.ConnectorState {
		rows := status()
		out := make([]metrics.ConnectorState, 0, len(rows))

		for _, r := range rows {
			out = append(out, metrics.ConnectorState{Connector: r.Connector, State: string(r.State)})
		}

		return out
	}
}
