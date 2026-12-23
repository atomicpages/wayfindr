package daemon_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/goleak"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/daemon"
	"github.com/atomicpages/wayfindr/internal/metrics"
	"github.com/atomicpages/wayfindr/internal/testutil/fakeas"
	"github.com/atomicpages/wayfindr/internal/testutil/fakeupstream"
	"github.com/atomicpages/wayfindr/internal/testutil/testcert"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// The tests in this file run a daemon with [metrics] on and read what its
// metrics Sinks record through ManualReaders (ADR 0025, design §7.8 step
// 13). No Sink exports: each one the daemon builds gets a reader from
// sinks, in place of the OTLP exporter.

// sinks records each metrics Sink a daemon builds, in order.
type sinks struct {
	mu    sync.Mutex
	built []*sinkReader
}

// sinkReader is one Sink's reader, with the options the Sink was built
// from. At shutdown it collects once more, as the periodic reader's flush
// does, and keeps what it found. Like the periodic reader, it can't collect
// under a canceled context, which is how Sink.Discard skips the flush.
type sinkReader struct {
	*sdkmetric.ManualReader

	opts metrics.Options

	mu      sync.Mutex
	final   map[string][]point
	shut    bool
	flushed bool
}

// point is one data point: its labels and value; a histogram's value is its
// count.
type point struct {
	Labels map[string]string
	Value  int64
}

// metricsOptions are h's daemon options with every metrics Sink collecting
// through a reader in the returned sinks.
func metricsOptions(t *testing.T, h host) (daemon.Options, *sinks) {
	t.Helper()
	s := &sinks{}
	opts := h.options(t)
	daemon.SetMetricsOptions(&opts, func(o metrics.Options) metrics.Options {
		r := &sinkReader{ManualReader: sdkmetric.NewManualReader(), opts: o}
		o.Reader = r
		s.mu.Lock()
		defer s.mu.Unlock()
		s.built = append(s.built, r)

		return o
	})

	return opts, s
}

func (s *sinks) list() []*sinkReader {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.built)
}

// waitBuilt waits until the daemon has built n Sinks, and returns them.
func (s *sinks) waitBuilt(t *testing.T, n int) []*sinkReader {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)

	for len(s.list()) < n {
		if time.Now().After(deadline) {
			t.Fatalf("daemon built %d metrics Sinks, want %d", len(s.list()), n)
		}

		time.Sleep(10 * time.Millisecond)
	}

	return s.list()
}

// Shutdown collects one last time, then shuts the reader down.
func (r *sinkReader) Shutdown(ctx context.Context) error {
	var rm metricdata.ResourceMetrics
	err := r.Collect(ctx, &rm)

	r.mu.Lock()
	r.shut = true
	r.flushed = err == nil

	if err == nil {
		r.final = pointsOf(&rm)
	}

	r.mu.Unlock()

	return errors.Join(err, r.ManualReader.Shutdown(ctx))
}

// waitDiscarded waits until the Sink was shut down, and fails the test if
// its shutdown flushed: a Sink whose endpoint or headers were replaced, or
// that metrics were turned off for, sends nothing more.
func (r *sinkReader) waitDiscarded(t *testing.T) {
	t.Helper()
	r.waitShut(t)
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.flushed {
		t.Error("the replaced metrics Sink flushed; it should have been discarded")
	}
}

// isShut reports whether the Sink was shut down, and what its last
// collection found.
func (r *sinkReader) isShut() (bool, map[string][]point) {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.shut, r.final
}

// waitShut waits until the Sink was shut down, and returns its last
// collection; nil when it was discarded.
func (r *sinkReader) waitShut(t *testing.T) map[string][]point {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)

	for {
		if shut, final := r.isShut(); shut {
			return final
		}

		if time.Now().After(deadline) {
			t.Fatal("the replaced metrics Sink was never shut down")
		}

		time.Sleep(10 * time.Millisecond)
	}
}

// collect returns the wayfindr.* points the Sink holds now, by metric.
func (r *sinkReader) collect(t *testing.T) map[string][]point {
	t.Helper()
	var rm metricdata.ResourceMetrics

	if err := r.Collect(t.Context(), &rm); err != nil {
		t.Fatalf("collect metrics: %v", err)
	}

	return pointsOf(&rm)
}

// pointsOf reads the wayfindr.* metrics out of rm, each metric's points
// sorted by their labels.
func pointsOf(rm *metricdata.ResourceMetrics) map[string][]point {
	out := map[string][]point{}

	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if !strings.HasPrefix(m.Name, "wayfindr.") {
				continue
			}

			var ps []point

			switch data := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, dp := range data.DataPoints {
					ps = append(ps, point{Labels: labelsOf(dp.Attributes), Value: dp.Value})
				}
			case metricdata.Gauge[int64]:
				for _, dp := range data.DataPoints {
					ps = append(ps, point{Labels: labelsOf(dp.Attributes), Value: dp.Value})
				}
			case metricdata.Histogram[float64]:
				for _, dp := range data.DataPoints {
					ps = append(ps, point{Labels: labelsOf(dp.Attributes), Value: int64(dp.Count)}) //nolint:gosec // G115: a test's count
				}
			case metricdata.Histogram[int64]:
				for _, dp := range data.DataPoints {
					ps = append(ps, point{Labels: labelsOf(dp.Attributes), Value: int64(dp.Count)}) //nolint:gosec // G115: a test's count
				}
			}

			slices.SortFunc(ps, func(a, b point) int { return strings.Compare(fmt.Sprint(a.Labels), fmt.Sprint(b.Labels)) })
			out[m.Name] = ps
		}
	}

	return out
}

// labelsOf is set's labels as a map.
func labelsOf(set attribute.Set) map[string]string {
	out := map[string]string{}

	for it := set.Iter(); it.Next(); {
		kv := it.Attribute()
		out[string(kv.Key)] = kv.Value.String()
	}

	return out
}

// stateGauge is the state gauge's points for connector in state: 1 for
// it, 0 for every other state.
func stateGauge(connector, state string) []point {
	var ps []point

	for _, s := range []string{"auth_error", "needs_auth", "ready", "starting", "unreachable"} {
		var v int64

		if s == state {
			v = 1
		}

		ps = append(ps, point{Labels: map[string]string{"connector": connector, "state": s}, Value: v})
	}

	return ps
}

// metricsTable is a [metrics] table that is on, at the detailed tier. The
// endpoint is never dialed: the tests' Sinks have readers instead.
func metricsTable(extra map[string]any) map[string]any {
	m := map[string]any{"enabled": true, "endpoint": "http://127.0.0.1:4318", "detail": "detailed"}

	for k, v := range extra {
		m[k] = v
	}

	return m
}

// callResult calls call_tool on name and returns the result, an isError
// one included.
func callResult(t *testing.T, cs *mcp.ClientSession, name string) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "call_tool", Arguments: map[string]any{"name": name}})

	if err != nil {
		t.Fatalf("call_tool %s: %v", name, err)
	}

	return res
}

// waitRetention waits until the call log's calls.retention is want: the mark
// that a reload has begun to apply, since Reload sets it beside the running
// config, before it applies [metrics] and waits on connects. What a reload
// changes is waited for separately, as these tests do.
func (r running) waitRetention(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)

	for r.calls(t).Retention != want {
		if time.Now().After(deadline) {
			t.Fatalf("the reload to calls.retention %s never applied", want)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

// TestMetricsLabelCallsWithConfiguredNamesOnly: a call to a configured
// connector is labeled with it, and its tool once the call reached the
// upstream; a connector the config doesn't name becomes unknown, and so
// does the tool of a call refused before the upstream, which records no
// duration.
func TestMetricsLabelCallsWithConfiguredNamesOnly(t *testing.T) {
	h := newHost(t)
	opts, built := metricsOptions(t, h)
	r := serve(t, h, opts, map[string]any{
		"server":     map[string]any{"listen": freeAddr(t)},
		"metrics":    metricsTable(nil),
		"connectors": map[string]any{"files": stdioConnector(t, fakeupstream.V20251125)},
	})
	r.waitStatus(t, "files synced", synced("files"))

	call(t, r.mcp, "call_tool", map[string]any{"name": "files.echo"})

	for _, name := range []string{"bogus.echo", "files.nope"} {
		if res := callResult(t, r.mcp, name); !res.IsError {
			t.Fatalf("call_tool %s succeeded, want it refused", name)
		}
	}

	got := built.waitBuilt(t, 1)[0].collect(t)
	want := map[string][]point{
		"wayfindr.calls": {
			{Labels: map[string]string{"connector": "files", "result": "ok", "token": "default", "tool": "echo"}, Value: 1},
			{Labels: map[string]string{"connector": "files", "result": "rejected", "token": "default", "tool": "unknown"}, Value: 1},
			{Labels: map[string]string{"connector": "unknown", "result": "rejected", "token": "default", "tool": "unknown"}, Value: 1},
		},
		"wayfindr.call.duration": {
			{Labels: map[string]string{"connector": "files", "tool": "echo"}, Value: 1},
		},
		"wayfindr.call.errors": {
			{Labels: map[string]string{"connector": "files", "error_kind": "unknown_tool"}, Value: 1},
			{Labels: map[string]string{"connector": "unknown", "error_kind": "unknown_tool"}, Value: 1},
		},
	}

	for name, w := range want {
		if diff := cmp.Diff(w, got[name]); diff != "" {
			t.Errorf("%s (-want +got):\n%s", name, diff)
		}
	}
}

// TestMetricsCountTransitionsFromTheLastState: each transition is counted
// from the connector's last state, unknown for its first. A removed
// connector leaves the state gauge, and its last state is forgotten, so
// once added again its first transition is from unknown once more. A
// reload that leaves [metrics] as it was keeps the Sink.
func TestMetricsCountTransitionsFromTheLastState(t *testing.T) {
	h := newHost(t)
	opts, built := metricsOptions(t, h)
	listen := freeAddr(t)
	files := stdioConnector(t, fakeupstream.V20251125)
	cfg := func(connectors map[string]any) map[string]any {
		return map[string]any{
			"server":     map[string]any{"listen": listen},
			"metrics":    metricsTable(nil),
			"connectors": connectors,
		}
	}
	r := serve(t, h, opts, cfg(map[string]any{"files": files}))
	r.waitStatus(t, "files synced", synced("files"))
	sink := built.waitBuilt(t, 1)[0]

	transitions := func(firsts int64) []point {
		return []point{
			{Labels: map[string]string{"connector": "files", "from": "starting", "to": "ready"}, Value: firsts},
			{Labels: map[string]string{"connector": "files", "from": "unknown", "to": "starting"}, Value: firsts},
		}
	}
	got := sink.collect(t)

	if diff := cmp.Diff(transitions(1), got["wayfindr.connector.state.transitions"]); diff != "" {
		t.Errorf("transitions after startup (-want +got):\n%s", diff)
	}

	if diff := cmp.Diff(stateGauge("files", "ready"), got["wayfindr.connector.state"]); diff != "" {
		t.Errorf("state gauge after startup (-want +got):\n%s", diff)
	}

	h.writeConfig(t, cfg(map[string]any{}))
	r.waitStatus(t, "files removed", func(s admin.Status) bool { return len(s.Connectors) == 0 })

	if got := sink.collect(t)["wayfindr.connector.state"]; len(got) != 0 {
		t.Errorf("state gauge after files was removed = %+v, want no points", got)
	}

	h.writeConfig(t, cfg(map[string]any{"files": files}))
	r.waitStatus(t, "files synced again", synced("files"))

	if diff := cmp.Diff(transitions(2), sink.collect(t)["wayfindr.connector.state.transitions"]); diff != "" {
		t.Errorf("transitions after files was added again (-want +got):\n%s", diff)
	}

	if n := len(built.list()); n != 1 {
		t.Errorf("daemon built %d metrics Sinks over reloads that left [metrics] alone, want 1", n)
	}
}

// TestMetricsReloadSwapsTheSinkOnlyWhenItsOptionsChange: a reload that
// changes [metrics] builds a new Sink and shuts the old one down, flushing
// it when the endpoint and headers stay, and discarding it when the
// endpoint moves; one that changes something else keeps the Sink; one that
// turns metrics off discards it and leaves none.
func TestMetricsReloadSwapsTheSinkOnlyWhenItsOptionsChange(t *testing.T) {
	h := newHost(t)
	opts, built := metricsOptions(t, h)
	listen := freeAddr(t)
	cfg := func(retention string, m map[string]any) map[string]any {
		return map[string]any{
			"server":     map[string]any{"listen": listen},
			"calls":      map[string]any{"retention": retention},
			"metrics":    m,
			"connectors": map[string]any{"files": stdioConnector(t, fakeupstream.V20251125)},
		}
	}
	r := serve(t, h, opts, cfg("1h", metricsTable(nil)))
	r.waitStatus(t, "files synced", synced("files"))
	first := built.waitBuilt(t, 1)[0]

	h.writeConfig(t, cfg("2h", metricsTable(nil)))
	r.waitRetention(t, "2h0m0s")

	// That is before the reload applied [metrics], which follows the
	// retention: so this early read is not what pins that the reload built
	// none. It holds since this reload leaves [metrics] alone, and a Sink
	// it wrongly built is still counted at the end, once the later reloads
	// applied theirs.
	if n := len(built.list()); n != 1 {
		t.Fatalf("daemon built %d metrics Sinks after a reload that left [metrics] alone, want 1", n)
	}

	call(t, r.mcp, "call_tool", map[string]any{"name": "files.echo"})
	h.writeConfig(t, cfg("3h", metricsTable(map[string]any{"interval": "30s"})))
	r.waitRetention(t, "3h0m0s")
	all := built.waitBuilt(t, 2)

	if got := all[1].opts.Interval; got != 30*time.Second {
		t.Errorf("new Sink's interval = %v, want 30s", got)
	}

	// The old Sink flushed what it had recorded.
	flushed := first.waitShut(t)["wayfindr.calls"]

	if len(flushed) != 1 || flushed[0].Value != 1 {
		t.Errorf("replaced Sink flushed wayfindr.calls %+v, want the one call", flushed)
	}

	if shut, _ := all[1].isShut(); shut {
		t.Error("the new Sink is shut down")
	}

	call(t, r.mcp, "call_tool", map[string]any{"name": "files.echo"})
	h.writeConfig(t, cfg("4h", metricsTable(map[string]any{"interval": "30s", "endpoint": "http://127.0.0.1:4319"})))
	r.waitRetention(t, "4h0m0s")
	all = built.waitBuilt(t, 3)

	if got := all[2].opts.Endpoint; got != "http://127.0.0.1:4319" {
		t.Errorf("new Sink's endpoint = %q, want the moved one", got)
	}

	all[1].waitDiscarded(t)

	h.writeConfig(t, cfg("5h", map[string]any{"enabled": false}))
	r.waitRetention(t, "5h0m0s")
	all[2].waitDiscarded(t)

	if n := len(built.list()); n != 3 {
		t.Errorf("daemon built %d metrics Sinks, want none after metrics were turned off", n)
	}
}

// TestMetricsHeaderSecret: a header whose secret isn't stored leaves no
// Sink, and the error names the header; setting the secret builds a Sink
// that sends its value, setting it again rebuilds it with the new value and
// discards the old Sink, which never sends the old value again, and setting
// another secret changes nothing. Each Sink masks its header's value in a
// failed export's error.
func TestMetricsHeaderSecret(t *testing.T) {
	h := newHost(t)
	opts, built := metricsOptions(t, h)
	logs := &syncBuffer{}
	opts.Logger = zerolog.New(zerolog.MultiLevelWriter(logs, zerolog.NewTestWriter(t))).Level(zerolog.InfoLevel)
	r := serve(t, h, opts, map[string]any{
		"server":  map[string]any{"listen": freeAddr(t)},
		"metrics": metricsTable(map[string]any{"headers": map[string]string{"Authorization": "Bearer ${secret:otlp_key}"}}),
	})
	r.waitStatus(t, "the daemon serving", func(admin.Status) bool { return true })
	base := "http://" + r.addr

	if n := len(built.list()); n != 0 {
		t.Fatalf("daemon built %d metrics Sinks without the header's secret, want none", n)
	}

	if l := logs.String(); !strings.Contains(l, `"header":"Authorization"`) || !strings.Contains(l, "metrics header unresolved") {
		t.Errorf("log does not name the unresolved header:\n%s", l)
	}

	putSecret(t, r.client, base, "otlp_key", "key-one-3f9a")
	first := built.waitBuilt(t, 1)[0]

	if diff := cmp.Diff(map[string]string{"Authorization": "Bearer key-one-3f9a"}, first.opts.Headers); diff != "" {
		t.Errorf("first Sink's headers (-want +got):\n%s", diff)
	}

	putSecret(t, r.client, base, "otlp_key", "key-two-7c1e")
	second := built.waitBuilt(t, 2)[1]

	if diff := cmp.Diff(map[string]string{"Authorization": "Bearer key-two-7c1e"}, second.opts.Headers); diff != "" {
		t.Errorf("rebuilt Sink's headers (-want +got):\n%s", diff)
	}

	if got := second.opts.Redact.Apply("echoed: Bearer key-two-7c1e"); got != "echoed: Bearer ${secret:otlp_key}" {
		t.Errorf("rebuilt Sink's Redact makes %q, want the value masked by its reference", got)
	}

	first.waitDiscarded(t)
	putSecret(t, r.client, base, "unrelated", "value-0000")

	if n := len(built.list()); n != 2 {
		t.Errorf("daemon built %d metrics Sinks after an unrelated secret set, want 2", n)
	}

	if l := logs.String(); strings.Contains(l, "key-one-3f9a") || strings.Contains(l, "key-two-7c1e") {
		t.Error("the log holds a header's value")
	}
}

// slowSinks records each metrics Sink a daemon builds, like sinks, and the
// final exports their shutdowns send. The first Sink is slow: its final
// export waits until the test releases it, as one to a collector that has
// not answered yet would. Every later Sink is released when it is built.
type slowSinks struct {
	mu      sync.Mutex
	built   []*slowReader
	exports []sentExport
}

// sentExport is one final export a Sink's shutdown sent: where it went,
// and the Authorization header it carried.
type sentExport struct {
	Endpoint      string
	Authorization string
}

// slowReader is one Sink's reader. Its Shutdown exports only if the
// shutdown's context is still live once the reader is released, as the
// periodic reader collects and sends only under a live context: Discard's
// context is canceled already, and a canceled flush ends the wait.
type slowReader struct {
	*sdkmetric.ManualReader

	opts  metrics.Options
	sinks *slowSinks

	// waiting is closed once Shutdown waits for release; returned once
	// Shutdown returns.
	waiting  chan struct{}
	returned chan struct{}
	release  chan struct{}
	released sync.Once
}

// slowMetricsOptions are h's daemon options with every metrics Sink
// collecting through a reader in the returned slowSinks.
func slowMetricsOptions(t *testing.T, h host) (daemon.Options, *slowSinks) {
	t.Helper()
	s := &slowSinks{}
	opts := h.options(t)
	daemon.SetMetricsOptions(&opts, func(o metrics.Options) metrics.Options {
		r := &slowReader{
			ManualReader: sdkmetric.NewManualReader(),
			opts:         o,
			sinks:        s,
			waiting:      make(chan struct{}),
			returned:     make(chan struct{}),
			release:      make(chan struct{}),
		}
		o.Reader = r
		s.mu.Lock()
		defer s.mu.Unlock()

		if len(s.built) > 0 {
			r.releaseExport()
		}

		s.built = append(s.built, r)

		return o
	})
	// So a failed test never leaves a shutdown waiting.
	t.Cleanup(func() {
		for _, r := range s.list() {
			r.releaseExport()
		}
	})

	return opts, s
}

func (s *slowSinks) list() []*slowReader {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.built)
}

func (s *slowSinks) sent() []sentExport {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.exports)
}

// waitBuilt waits until the daemon has built n Sinks, and returns them.
func (s *slowSinks) waitBuilt(t *testing.T, n int) []*slowReader {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)

	for len(s.list()) < n {
		if time.Now().After(deadline) {
			t.Fatalf("daemon built %d metrics Sinks, want %d", len(s.list()), n)
		}

		time.Sleep(10 * time.Millisecond)
	}

	return s.list()
}

func (r *slowReader) releaseExport() { r.released.Do(func() { close(r.release) }) }

// Shutdown waits for release or for ctx to end, and then exports, as a
// final collection, if ctx is still live.
func (r *slowReader) Shutdown(ctx context.Context) error {
	defer close(r.returned)

	if ctx.Err() == nil {
		close(r.waiting)

		select {
		case <-r.release:
		case <-ctx.Done():
		}
	}

	if ctx.Err() == nil {
		var rm metricdata.ResourceMetrics

		if err := r.Collect(ctx, &rm); err == nil {
			r.sinks.mu.Lock()
			r.sinks.exports = append(r.sinks.exports, sentExport{Endpoint: r.opts.Endpoint, Authorization: r.opts.Headers["Authorization"]})
			r.sinks.mu.Unlock()
		}
	}

	return errors.Join(ctx.Err(), r.ManualReader.Shutdown(ctx))
}

// waitClosed waits until ch is closed, failing the test, naming what, if
// it isn't within 15s.
func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()

	select {
	case <-ch:
	case <-time.After(15 * time.Second):
		t.Fatalf("%s within 15s", what)
	}
}

// TestMetricsReplacedFlushIsCanceledWhenItsDestinationChanges: a Sink
// replaced on a change of interval flushes in the background to the same
// endpoint with the same headers. When, while that flush still waits on
// the collector, metrics are turned off, the endpoint moves, or the
// header's secret is set to a new value, the flush is canceled: nothing
// more reaches the old endpoint or carries the old header value, even once
// the collector would answer.
func TestMetricsReplacedFlushIsCanceledWhenItsDestinationChanges(t *testing.T) {
	const header = "Bearer ${secret:otlp_key}"

	tests := []struct {
		name string
		// change makes the replaced Sink's destination stale.
		change func(t *testing.T, h host, r running, cfg func(string, map[string]any) map[string]any, built *slowSinks)
		want   []sentExport
	}{
		{
			name: "metrics off",
			change: func(t *testing.T, h host, r running, cfg func(string, map[string]any) map[string]any, _ *slowSinks) {
				h.writeConfig(t, cfg("3h", map[string]any{"enabled": false}))
				r.waitRetention(t, "3h0m0s")
			},
		},
		{
			name: "endpoint moved",
			change: func(t *testing.T, h host, _ running, cfg func(string, map[string]any) map[string]any, built *slowSinks) {
				h.writeConfig(t, cfg("3h", metricsTable(map[string]any{
					"interval": "2h", "timeout": "10m", "endpoint": "http://127.0.0.1:4319",
					"headers": map[string]string{"Authorization": header},
				})))
				built.waitBuilt(t, 3)
			},
			want: []sentExport{{Endpoint: "http://127.0.0.1:4319", Authorization: "Bearer key-one-3f9a"}},
		},
		{
			name: "header secret set",
			change: func(t *testing.T, _ host, r running, _ func(string, map[string]any) map[string]any, built *slowSinks) {
				putSecret(t, r.client, "http://"+r.addr, "otlp_key", "key-two-7c1e")
				built.waitBuilt(t, 3)
			},
			want: []sentExport{{Endpoint: "http://127.0.0.1:4318", Authorization: "Bearer key-two-7c1e"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHost(t)
			opts, built := slowMetricsOptions(t, h)
			listen := freeAddr(t)
			cfg := func(retention string, m map[string]any) map[string]any {
				return map[string]any{
					"server":  map[string]any{"listen": listen},
					"calls":   map[string]any{"retention": retention},
					"metrics": m,
				}
			}
			table := func(interval string) map[string]any {
				return metricsTable(map[string]any{
					"interval": interval, "timeout": "10m",
					"headers": map[string]string{"Authorization": header},
				})
			}
			r := serve(t, h, opts, cfg("1h", table("1h")))
			r.waitStatus(t, "the daemon serving", func(admin.Status) bool { return true })
			putSecret(t, r.client, "http://"+r.addr, "otlp_key", "key-one-3f9a")
			first := built.waitBuilt(t, 1)[0]

			// Only the interval changes: the first Sink flushes in the
			// background, and its export waits on the collector.
			h.writeConfig(t, cfg("2h", table("2h")))
			r.waitRetention(t, "2h0m0s")
			waitClosed(t, first.waiting, "the replaced Sink never began its flush")

			tt.change(t, h, r, cfg, built)
			waitClosed(t, first.returned, "the replaced Sink's flush was not canceled")
			// The collector answers now, too late: the flush is over.
			first.releaseExport()
			r.stop()

			if diff := cmp.Diff(tt.want, built.sent()); diff != "" {
				t.Errorf("final exports (-want +got):\n%s", diff)
			}
		})
	}
}

// TestShutdownCancelsAReplacedFlushPastTheDrainBudget: a replaced Sink's
// background flush whose collector never answers, with a [metrics] timeout
// far past the drain budget, holds shutdown only until that budget ends,
// when it is canceled and sends nothing. The running Sink still flushes.
func TestShutdownCancelsAReplacedFlushPastTheDrainBudget(t *testing.T) {
	t.Cleanup(func() { goleak.VerifyNone(t) })

	// The drain timeout and the grace after it (design §7.8), plus a margin.
	const budget = 10*time.Second + time.Second + 3*time.Second

	h := newHost(t)
	opts, built := slowMetricsOptions(t, h)
	listen := freeAddr(t)
	cfg := func(retention, interval string) map[string]any {
		return map[string]any{
			"server":  map[string]any{"listen": listen},
			"calls":   map[string]any{"retention": retention},
			"metrics": metricsTable(map[string]any{"interval": interval, "timeout": "10m"}),
		}
	}
	r := serve(t, h, opts, cfg("1h", "1h"))
	first := built.waitBuilt(t, 1)[0]
	h.writeConfig(t, cfg("2h", "2h"))
	r.waitRetention(t, "2h0m0s")
	waitClosed(t, first.waiting, "the replaced Sink never began its flush")

	start := time.Now()
	r.stop()
	took := time.Since(start)
	t.Logf("Serve returned %v after shutdown began", took.Round(time.Millisecond))

	if took > budget {
		t.Errorf("shutdown took %v with a replaced Sink's flush hanging, want under %v", took, budget)
	}

	waitClosed(t, first.returned, "the replaced Sink's flush did not return")
	want := []sentExport{{Endpoint: "http://127.0.0.1:4318"}}

	if diff := cmp.Diff(want, built.sent()); diff != "" {
		t.Errorf("final exports (-want +got):\n%s", diff)
	}
}

// TestShutdownFlushesMetricsBeforeTheManagerCloses: the Sink's last
// collection, at shutdown, still sees every connector's state, so it ran
// before the manager closed (and so before the store), and holds the calls
// recorded until then.
func TestShutdownFlushesMetricsBeforeTheManagerCloses(t *testing.T) {
	h := newHost(t)
	opts, built := metricsOptions(t, h)
	r := serve(t, h, opts, map[string]any{
		"server":     map[string]any{"listen": freeAddr(t)},
		"metrics":    metricsTable(nil),
		"connectors": map[string]any{"files": stdioConnector(t, fakeupstream.V20251125)},
	})
	r.waitStatus(t, "files synced", synced("files"))
	call(t, r.mcp, "call_tool", map[string]any{"name": "files.echo"})
	sink := built.waitBuilt(t, 1)[0]
	r.stop()

	shut, final := sink.isShut()

	if !shut {
		t.Fatal("the Sink was not shut down when Serve returned")
	}

	want := map[string][]point{
		"wayfindr.connector.state": stateGauge("files", "ready"),
		"wayfindr.calls":           {{Labels: map[string]string{"connector": "files", "result": "ok", "token": "default", "tool": "echo"}, Value: 1}},
	}

	for name, w := range want {
		if diff := cmp.Diff(w, final[name]); diff != "" {
			t.Errorf("%s at shutdown (-want +got):\n%s", name, diff)
		}
	}
}

// waitPoints waits until the Sink's collection of name satisfies ok, and
// returns the points. A Sink's gauges and counters are read at collection
// time, and a sync's callback can follow the status that reports it by a
// moment.
func (r *sinkReader) waitPoints(t *testing.T, name string, ok func([]point) bool) []point {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)

	for {
		got := r.collect(t)[name]

		if ok(got) {
			return got
		}

		if time.Now().After(deadline) {
			t.Fatalf("%s never reached the wanted points; last: %+v", name, got)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

func haveValue(want int64) func([]point) bool {
	return func(ps []point) bool { return len(ps) == 1 && ps[0].Value == want }
}

// TestMetricsCountSearchesByToken: a search_tools call, and a names
// lookup, are counted with the caller's token, their kind, and the
// embedding mode (none for a names lookup).
func TestMetricsCountSearchesByToken(t *testing.T) {
	h := newHost(t)
	opts, built := metricsOptions(t, h)
	r := serve(t, h, opts, map[string]any{
		"server":     map[string]any{"listen": freeAddr(t)},
		"metrics":    metricsTable(nil),
		"connectors": map[string]any{"files": stdioConnector(t, fakeupstream.V20251125)},
	})
	r.waitStatus(t, "files synced", synced("files"))

	call(t, r.mcp, "search_tools", map[string]any{"query": "echo"})
	call(t, r.mcp, "search_tools", map[string]any{"names": []string{"files.echo"}})

	got := built.waitBuilt(t, 1)[0].collect(t)
	want := []point{
		{Labels: map[string]string{"kind": "names", "mode": "none", "result": "ok", "token": "default"}, Value: 1},
		{Labels: map[string]string{"kind": "search", "mode": "off", "result": "ok", "token": "default"}, Value: 1},
	}

	if diff := cmp.Diff(want, got["wayfindr.searches"]); diff != "" {
		t.Errorf("wayfindr.searches (-want +got):\n%s", diff)
	}

	wantTime := []point{
		{Labels: map[string]string{"kind": "names"}, Value: 1},
		{Labels: map[string]string{"kind": "search"}, Value: 1},
	}

	if diff := cmp.Diff(wantTime, got["wayfindr.search.duration"]); diff != "" {
		t.Errorf("wayfindr.search.duration (-want +got):\n%s", diff)
	}

	if diff := cmp.Diff([]point{{Labels: map[string]string{}, Value: 2}}, got["wayfindr.search.results"]); diff != "" {
		t.Errorf("wayfindr.search.results (-want +got):\n%s", diff)
	}
}

// TestMetricsCountSyncsAndTools: a sync of a configured connector is
// counted with its duration, and its tool count is on the tools gauge until
// the connector is removed, when the series ends.
func TestMetricsCountSyncsAndTools(t *testing.T) {
	h := newHost(t)
	opts, built := metricsOptions(t, h)
	listen := freeAddr(t)
	files := stdioConnector(t, fakeupstream.V20251125)
	cfg := func(connectors map[string]any) map[string]any {
		return map[string]any{
			"server":     map[string]any{"listen": listen},
			"metrics":    metricsTable(nil),
			"connectors": connectors,
		}
	}
	r := serve(t, h, opts, cfg(map[string]any{"files": files}))
	status := r.waitStatus(t, "files synced", synced("files"))
	c, _ := connector(status, "files")
	sink := built.waitBuilt(t, 1)[0]

	tools := sink.waitPoints(t, "wayfindr.catalog.tools", func(ps []point) bool { return len(ps) == 1 })
	wantTools := []point{{Labels: map[string]string{"connector": "files"}, Value: int64(c.Tools)}}

	if diff := cmp.Diff(wantTools, tools); diff != "" {
		t.Errorf("wayfindr.catalog.tools (-want +got):\n%s", diff)
	}

	got := sink.collect(t)
	wantSyncs := []point{{Labels: map[string]string{"connector": "files", "result": "ok"}, Value: 1}}

	if diff := cmp.Diff(wantSyncs, got["wayfindr.catalog.syncs"]); diff != "" {
		t.Errorf("wayfindr.catalog.syncs (-want +got):\n%s", diff)
	}

	wantTime := []point{{Labels: map[string]string{"connector": "files"}, Value: 1}}

	if diff := cmp.Diff(wantTime, got["wayfindr.catalog.sync.duration"]); diff != "" {
		t.Errorf("wayfindr.catalog.sync.duration (-want +got):\n%s", diff)
	}

	h.writeConfig(t, cfg(map[string]any{}))
	r.waitStatus(t, "files removed", func(s admin.Status) bool { return len(s.Connectors) == 0 })

	if got := sink.collect(t)["wayfindr.catalog.tools"]; len(got) != 0 {
		t.Errorf("wayfindr.catalog.tools after files was removed = %+v, want no points", got)
	}
}

// TestMetricsPendingEmbeddings: the pending gauge has no point without an
// embedder; with one whose provider fails, it counts every tool of the
// catalog; and once the provider answers, it drops to zero.
func TestMetricsPendingEmbeddings(t *testing.T) {
	pending := func(t *testing.T, embedding map[string]any) (*sinkReader, int) {
		t.Helper()
		h := newHost(t)
		opts, built := metricsOptions(t, h)
		cfg := map[string]any{
			"server":     map[string]any{"listen": freeAddr(t)},
			"metrics":    metricsTable(nil),
			"connectors": map[string]any{"files": stdioConnector(t, fakeupstream.V20251125)},
		}

		if embedding != nil {
			cfg["embedding"] = embedding
		}

		r := serve(t, h, opts, cfg)
		status := r.waitStatus(t, "files synced", synced("files"))
		c, _ := connector(status, "files")

		return built.waitBuilt(t, 1)[0], c.Tools
	}

	t.Run("no embedder", func(t *testing.T) {
		sink, _ := pending(t, nil)

		if got := sink.collect(t)["wayfindr.catalog.embed.pending"]; len(got) != 0 {
			t.Errorf("wayfindr.catalog.embed.pending = %+v with no embedder, want no points", got)
		}
	})

	t.Run("provider failing", func(t *testing.T) {
		down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "down", http.StatusInternalServerError)
		}))
		t.Cleanup(down.Close)

		sink, tools := pending(t, map[string]any{"base_url": down.URL + "/v1", "model": "test-embed", "dimensions": 4})
		got := sink.waitPoints(t, "wayfindr.catalog.embed.pending", haveValue(int64(tools)))

		if diff := cmp.Diff([]point{{Labels: map[string]string{}, Value: int64(tools)}}, got); diff != "" {
			t.Errorf("wayfindr.catalog.embed.pending (-want +got):\n%s", diff)
		}
	})

	t.Run("provider answering", func(t *testing.T) {
		up := httptest.NewServer(&embeddings{})
		t.Cleanup(up.Close)

		sink, _ := pending(t, map[string]any{"base_url": up.URL + "/v1", "model": "test-embed", "dimensions": 4})
		sink.waitPoints(t, "wayfindr.catalog.embed.pending", haveValue(0))
	})
}

// failingLists is a proxy in front of an upstream that, once failing is set,
// answers each tools/list with a JSON-RPC error and forwards the rest, so
// the connector's session stays up.
type failingLists struct {
	*httptest.Server
	failing atomic.Bool
}

func listFailer(t *testing.T, target string) *failingLists {
	t.Helper()
	proxy := reverseProxy(t, target)
	f := &failingLists{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !f.failing.Load() || r.Method != http.MethodPost {
			proxy.ServeHTTP(w, r)

			return
		}

		body, err := io.ReadAll(r.Body)

		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)

			return
		}

		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}

		if json.Unmarshal(body, &req) != nil || req.Method != "tools/list" {
			r.Body = io.NopCloser(bytes.NewReader(body))
			proxy.ServeHTTP(w, r)

			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32603,"message":"list failed"}}`, req.ID)
	}))
	t.Cleanup(func() {
		f.CloseClientConnections()
		f.Close()
	})

	return f
}

// TestMetricsFailedSyncKeepsTheLastToolCount: a sync that fails is counted
// as an error, and the tools gauge keeps the count of the last good sync:
// the catalog still holds those tools.
func TestMetricsFailedSyncKeepsTheLastToolCount(t *testing.T) {
	t.Cleanup(func() { goleak.VerifyNone(t) })
	issues := listFailer(t, fakeupstream.StartStreamable(t, fakeupstream.V20251125).URL)
	clock := newFakeClock()
	h := newHost(t)
	opts, built := metricsOptions(t, h)
	opts.Clock = clock
	opts.Jitter = func() float64 { return 0 }
	r := serve(t, h, opts, map[string]any{
		"server":     map[string]any{"listen": freeAddr(t)},
		"index":      map[string]any{"refresh_interval": "1h"},
		"metrics":    metricsTable(nil),
		"connectors": map[string]any{"issues": map[string]any{"url": issues.URL}},
	})
	status := r.waitStatus(t, "issues synced", syncedOne("issues"))
	c, _ := connector(status, "issues")
	sink := built.waitBuilt(t, 1)[0]
	wantTools := []point{{Labels: map[string]string{"connector": "issues"}, Value: int64(c.Tools)}}

	if diff := cmp.Diff(wantTools, sink.waitPoints(t, "wayfindr.catalog.tools", func(ps []point) bool { return len(ps) == 1 })); diff != "" {
		t.Fatalf("wayfindr.catalog.tools after the first sync (-want +got):\n%s", diff)
	}

	// The upstream starts refusing tools/list; the poll's sync fails.
	issues.failing.Store(true)
	clock.waitArmed(t, epoch.Add(54*time.Minute))
	clock.advance(54 * time.Minute)

	failed := point{Labels: map[string]string{"connector": "issues", "result": "error"}, Value: 1}
	sink.waitPoints(t, "wayfindr.catalog.syncs", func(ps []point) bool {
		return slices.ContainsFunc(ps, func(p point) bool { return cmp.Equal(p, failed) })
	})

	if diff := cmp.Diff(wantTools, sink.collect(t)["wayfindr.catalog.tools"]); diff != "" {
		t.Errorf("wayfindr.catalog.tools after a failed sync (-want +got):\n%s", diff)
	}

	r.stop()
}

// TestMetricsCountTokenRefreshes: an OAuth connector whose access token
// lives less than the refresh window (fakeas issues 30s ones) is refreshed
// before its first use, and the refresh is counted as ok.
func TestMetricsCountTokenRefreshes(t *testing.T) {
	t.Cleanup(func() { goleak.VerifyNone(t) })
	as := fakeas.Start(t,
		fakeas.WithResourceHandler(reverseProxy(t, fakeupstream.StartStreamable(t, fakeupstream.V20251125).URL)),
		fakeas.WithTokenLifetime(30*time.Second))
	h := newHost(t)
	opts, built := metricsOptions(t, h)
	cfg := oauthConfig(freeAddr(t), as.ResourceURL)
	cfg["metrics"] = metricsTable(nil)
	r := serve(t, h, opts, cfg)
	r.waitStatus(t, "linear needs_auth", stateIs("linear", upstream.StateNeedsAuth))
	authorizeLinear(t, r)

	got := built.waitBuilt(t, 1)[0].waitPoints(t, "wayfindr.token.refreshes", func(ps []point) bool { return len(ps) > 0 })

	for _, p := range got {
		if p.Labels["connector"] != "linear" || p.Labels["outcome"] != "ok" || p.Value < 1 {
			t.Errorf("wayfindr.token.refreshes point = %+v, want only linear's ok refreshes", p)
		}
	}

	r.stop()
}

// warningGauge is the warnings gauge's points for connector with the
// warning code active: 1 for it, 0 for every other code.
func warningGauge(connector, active string) []point {
	var ps []point

	for _, code := range []string{"certificate_expiring", "no_refresh", "refresh_expiring", "registration_expiring", "stuck"} {
		var v int64

		if code == active {
			v = 1
		}

		ps = append(ps, point{Labels: map[string]string{"connector": connector, "code": code}, Value: v})
	}

	return ps
}

// TestMetricsWarningsGaugeShowsAWarningThenItsEnd: a client certificate
// that expires within a day is reported by the next health check as 1, and
// once the certificate is replaced, the next check drops it to 0 rather
// than leaving the series at 1.
func TestMetricsWarningsGaugeShowsAWarningThenItsEnd(t *testing.T) {
	t.Cleanup(func() { goleak.VerifyNone(t) })
	up := fakeupstream.StartStreamable(t, fakeupstream.V20250618)
	ca := testcert.NewCA(t)
	dir := t.TempDir()
	certPEM, keyPEM := ca.IssueUntil(t, "client-1", false, time.Now().Add(12*time.Hour))
	certFile := testcert.Write(t, dir, "c.pem", certPEM)
	keyFile := testcert.Write(t, dir, "c.key", keyPEM)
	clock := newFakeClock()
	h := newHost(t)
	opts, built := metricsOptions(t, h)
	opts.Clock = clock
	opts.Jitter = func() float64 { return 0 }
	r := serve(t, h, opts, map[string]any{
		"server":  map[string]any{"listen": freeAddr(t)},
		"metrics": metricsTable(nil),
		"connectors": map[string]any{"files": map[string]any{
			"url": up.URL,
			"tls": map[string]any{"cert_file": certFile, "key_file": keyFile},
		}},
	})
	r.waitStatus(t, "files ready", stateIs("files", upstream.StateReady))
	sink := built.waitBuilt(t, 1)[0]
	// The startup check has run: it arms the next one.
	clock.waitArmed(t, epoch.Add(15*time.Minute))

	if diff := cmp.Diff(warningGauge("files", "certificate_expiring"), sink.collect(t)["wayfindr.health.warnings"]); diff != "" {
		t.Errorf("warnings gauge with the certificate expiring (-want +got):\n%s", diff)
	}

	// The certificate is renewed; the next check sees it.
	certPEM, keyPEM = ca.IssueUntil(t, "client-1", false, time.Now().Add(90*24*time.Hour))
	testcert.Write(t, dir, "c.pem", certPEM)
	testcert.Write(t, dir, "c.key", keyPEM)
	clock.advance(15 * time.Minute)
	clock.waitArmed(t, epoch.Add(30*time.Minute))

	if diff := cmp.Diff(warningGauge("files", ""), sink.collect(t)["wayfindr.health.warnings"]); diff != "" {
		t.Errorf("warnings gauge after the certificate was renewed (-want +got):\n%s", diff)
	}

	r.stop()
}

// TestMetricsCallLogWriteDurationAndQueue: a call's store write is timed
// as an ok write, and once it is written the queue is empty. Nothing is
// dropped.
//
// A full queue is not tested here: the daemon's seams give no way to hold
// the writer, since the store is opened inside the daemon. The drop count
// is tested at the metrics package's Sink (TestCallLogDroppedCounts).
func TestMetricsCallLogWriteDurationAndQueue(t *testing.T) {
	t.Cleanup(func() { goleak.VerifyNone(t) })
	h := newHost(t)
	opts, built := metricsOptions(t, h)
	r := serve(t, h, opts, map[string]any{
		"server":     map[string]any{"listen": freeAddr(t)},
		"metrics":    metricsTable(nil),
		"connectors": map[string]any{"files": stdioConnector(t, fakeupstream.V20251125)},
	})
	r.waitStatus(t, "files synced", synced("files"))
	call(t, r.mcp, "call_tool", map[string]any{"name": "files.echo"})
	r.waitCalls(t, 1)
	sink := built.waitBuilt(t, 1)[0]
	// The write is timed once the store returns, just after the call is
	// listed.
	writes := sink.waitPoints(t, "wayfindr.calllog.write.duration", haveValue(1))
	got := sink.collect(t)

	wantWrites := []point{{Labels: map[string]string{"result": "ok"}, Value: 1}}

	if diff := cmp.Diff(wantWrites, writes); diff != "" {
		t.Errorf("wayfindr.calllog.write.duration (-want +got):\n%s", diff)
	}

	wantQueue := []point{{Labels: map[string]string{}, Value: 0}}

	if diff := cmp.Diff(wantQueue, got["wayfindr.calllog.queue"]); diff != "" {
		t.Errorf("wayfindr.calllog.queue (-want +got):\n%s", diff)
	}

	if ps, ok := got["wayfindr.calllog.dropped"]; ok {
		t.Errorf("wayfindr.calllog.dropped = %+v, want no points", ps)
	}

	r.stop()
}
