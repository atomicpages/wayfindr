package metrics_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/rs/zerolog"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/metrics"
)

// point is one data point of a counter or gauge: its labels and value.
type point struct {
	Labels map[string]string
	Value  int64
}

// histPoint is one histogram data point.
type histPoint struct {
	Labels  map[string]string
	Count   uint64
	Bounds  []float64
	Buckets []uint64
}

// family is one exported instrument as a test reads it.
type family struct {
	Unit        string
	Description string
	Points      []point
	Hist        []histPoint
}

func dur(d time.Duration) *time.Duration { return &d }

// newSink builds a Sink on a ManualReader with opts.
func newSink(t *testing.T, opts metrics.Options) (*metrics.Sink, *sdkmetric.ManualReader) {
	t.Helper()

	reader := sdkmetric.NewManualReader()
	opts.Reader = reader
	opts.Logger = zerolog.Nop()

	s, err := metrics.New(opts)

	if err != nil {
		t.Fatalf("New: %v", err)
	}

	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })

	return s, reader
}

// collect gathers the wayfindr.* instruments, by name.
func collect(t *testing.T, r sdkmetric.Reader) map[string]family {
	t.Helper()

	var rm metricdata.ResourceMetrics

	if err := r.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("Collect: %v", err)
	}

	return families(t, &rm)
}

// families reads the wayfindr.* instruments out of rm, with points sorted
// by their labels.
func families(t *testing.T, rm *metricdata.ResourceMetrics) map[string]family {
	t.Helper()

	got := map[string]family{}

	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if !strings.HasPrefix(m.Name, "wayfindr.") {
				continue
			}

			f := family{Unit: m.Unit, Description: m.Description}

			switch data := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, dp := range data.DataPoints {
					f.Points = append(f.Points, point{Labels: labels(dp.Attributes), Value: dp.Value})
				}
			case metricdata.Gauge[int64]:
				for _, dp := range data.DataPoints {
					f.Points = append(f.Points, point{Labels: labels(dp.Attributes), Value: dp.Value})
				}
			case metricdata.Histogram[float64]:
				for _, dp := range data.DataPoints {
					f.Hist = append(f.Hist, histPoint{
						Labels:  labels(dp.Attributes),
						Count:   dp.Count,
						Bounds:  slices.Clone(dp.Bounds),
						Buckets: slices.Clone(dp.BucketCounts),
					})
				}
			case metricdata.Histogram[int64]:
				for _, dp := range data.DataPoints {
					f.Hist = append(f.Hist, histPoint{
						Labels:  labels(dp.Attributes),
						Count:   dp.Count,
						Bounds:  slices.Clone(dp.Bounds),
						Buckets: slices.Clone(dp.BucketCounts),
					})
				}
			default:
				t.Fatalf("%s: unexpected data type %T", m.Name, m.Data)
			}

			slices.SortFunc(f.Points, func(a, b point) int {
				return strings.Compare(fmt.Sprint(a.Labels), fmt.Sprint(b.Labels))
			})
			slices.SortFunc(f.Hist, func(a, b histPoint) int {
				return strings.Compare(fmt.Sprint(a.Labels), fmt.Sprint(b.Labels))
			})
			got[m.Name] = f
		}
	}

	return got
}

func labels(set attribute.Set) map[string]string {
	out := map[string]string{}

	for it := set.Iter(); it.Next(); {
		kv := it.Attribute()
		out[string(kv.Key)] = kv.Value.String()
	}

	return out
}

func TestInstruments(t *testing.T) {
	s, r := newSink(t, metrics.Options{
		States: func() []metrics.ConnectorState {
			return []metrics.ConnectorState{{Connector: "github", State: "ready"}}
		},
	})

	s.Call(metrics.Call{Connector: "github", Token: "laptop", Result: "error", ErrorKind: "upstream", Duration: dur(time.Second)})
	s.Transition("github", "connecting", "ready")

	got := map[string]string{}

	for name, f := range collect(t, r) {
		if f.Description == "" {
			t.Errorf("%s has no description", name)
		}

		got[name] = f.Unit
	}

	want := map[string]string{
		"wayfindr.calls":                       "{call}",
		"wayfindr.call.duration":               "s",
		"wayfindr.call.errors":                 "{error}",
		"wayfindr.connector.state":             "",
		"wayfindr.connector.state.transitions": "{transition}",
		"wayfindr.build":                       "",
	}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("instrument units (-want +got):\n%s", diff)
	}
}

func TestCallsByDetailTier(t *testing.T) {
	calls := []metrics.Call{
		{Connector: "github", Tool: "create_issue", Token: "laptop", Result: "ok", Duration: dur(time.Second)},
		{Connector: "github", Tool: "create_issue", Token: "laptop", Result: "ok", Duration: dur(time.Second)},
		{Connector: "github", Tool: "list_repos", Token: "laptop", Result: "ok", Duration: dur(time.Second)},
		{Connector: "slack", Tool: "post", Token: "ci", Result: "rejected"},
	}

	tests := []struct {
		name         string
		detail       config.MetricsDetail
		wantCalls    []point
		wantDuration []map[string]string
	}{
		{
			name:   "core",
			detail: config.MetricsCore,
			wantCalls: []point{
				{Labels: map[string]string{"connector": "github", "token": "laptop", "result": "ok"}, Value: 3},
				{Labels: map[string]string{"connector": "slack", "token": "ci", "result": "rejected"}, Value: 1},
			},
			wantDuration: []map[string]string{{"connector": "github"}},
		},
		{
			name:   "detailed",
			detail: config.MetricsDetailed,
			wantCalls: []point{
				{Labels: map[string]string{"connector": "github", "tool": "create_issue", "token": "laptop", "result": "ok"}, Value: 2},
				{Labels: map[string]string{"connector": "github", "tool": "list_repos", "token": "laptop", "result": "ok"}, Value: 1},
				{Labels: map[string]string{"connector": "slack", "tool": "post", "token": "ci", "result": "rejected"}, Value: 1},
			},
			wantDuration: []map[string]string{
				{"connector": "github", "tool": "create_issue"},
				{"connector": "github", "tool": "list_repos"},
			},
		},
		{
			name:   "unset is core",
			detail: "",
			wantCalls: []point{
				{Labels: map[string]string{"connector": "github", "token": "laptop", "result": "ok"}, Value: 3},
				{Labels: map[string]string{"connector": "slack", "token": "ci", "result": "rejected"}, Value: 1},
			},
			wantDuration: []map[string]string{{"connector": "github"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, r := newSink(t, metrics.Options{Detail: tt.detail})

			for _, c := range calls {
				s.Call(c)
			}

			got := collect(t, r)

			if diff := cmp.Diff(tt.wantCalls, got["wayfindr.calls"].Points); diff != "" {
				t.Errorf("wayfindr.calls (-want +got):\n%s", diff)
			}

			var gotDuration []map[string]string

			for _, h := range got["wayfindr.call.duration"].Hist {
				gotDuration = append(gotDuration, h.Labels)
			}

			if diff := cmp.Diff(tt.wantDuration, gotDuration); diff != "" {
				t.Errorf("wayfindr.call.duration labels (-want +got):\n%s", diff)
			}
		})
	}
}

func TestCallDurationBuckets(t *testing.T) {
	s, r := newSink(t, metrics.Options{})

	// Bucket upper bounds are inclusive: 5ms lands in the first bucket,
	// just over it in the second; 120s (the default connector timeout) in
	// the 60–120s bucket, 300s in the last bounded one, over it in the
	// overflow bucket.
	for _, d := range []time.Duration{
		5 * time.Millisecond,
		5*time.Millisecond + time.Microsecond,
		120 * time.Second,
		300 * time.Second,
		301 * time.Second,
	} {
		s.Call(metrics.Call{Connector: "github", Result: "ok", Duration: dur(d)})
	}

	want := []histPoint{{
		Labels:  map[string]string{"connector": "github"},
		Count:   5,
		Bounds:  []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300},
		Buckets: []uint64{1, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1},
	}}

	if diff := cmp.Diff(want, collect(t, r)["wayfindr.call.duration"].Hist); diff != "" {
		t.Errorf("wayfindr.call.duration (-want +got):\n%s", diff)
	}
}

func TestCallWithoutDurationRecordsNoDuration(t *testing.T) {
	s, r := newSink(t, metrics.Options{})

	s.Call(metrics.Call{Connector: "github", Token: "laptop", Result: "rejected"})

	got := collect(t, r)

	if f, ok := got["wayfindr.call.duration"]; ok {
		t.Errorf("wayfindr.call.duration = %+v, want no points", f.Hist)
	}

	if len(got["wayfindr.calls"].Points) != 1 {
		t.Errorf("wayfindr.calls = %+v, want the call counted", got["wayfindr.calls"].Points)
	}
}

func TestCallErrorsOnlyWithErrorKind(t *testing.T) {
	s, r := newSink(t, metrics.Options{})

	s.Call(metrics.Call{Connector: "github", Result: "ok", Duration: dur(time.Second)})

	if f, ok := collect(t, r)["wayfindr.call.errors"]; ok {
		t.Fatalf("wayfindr.call.errors = %+v after a call without an error kind, want no points", f.Points)
	}

	s.Call(metrics.Call{Connector: "github", Result: "error", ErrorKind: "timeout", Duration: dur(time.Second)})
	s.Call(metrics.Call{Connector: "github", Result: "error", ErrorKind: "timeout", Duration: dur(time.Second)})
	s.Call(metrics.Call{Connector: "slack", Result: "error", ErrorKind: "auth"})

	want := []point{
		{Labels: map[string]string{"connector": "github", "error_kind": "timeout"}, Value: 2},
		{Labels: map[string]string{"connector": "slack", "error_kind": "auth"}, Value: 1},
	}

	if diff := cmp.Diff(want, collect(t, r)["wayfindr.call.errors"].Points); diff != "" {
		t.Errorf("wayfindr.call.errors (-want +got):\n%s", diff)
	}
}

func TestConnectorStateGaugeFollowsStates(t *testing.T) {
	var (
		mu     sync.Mutex
		states []metrics.ConnectorState
	)

	set := func(s ...metrics.ConnectorState) {
		mu.Lock()
		defer mu.Unlock()

		states = s
	}

	_, r := newSink(t, metrics.Options{
		StateNames: []string{"connecting", "ready", "failed"},
		States: func() []metrics.ConnectorState {
			mu.Lock()
			defer mu.Unlock()

			return slices.Clone(states)
		},
	})

	set(
		metrics.ConnectorState{Connector: "github", State: "ready"},
		metrics.ConnectorState{Connector: "slack", State: "connecting"},
	)

	gauge := func(connector string, connecting, ready, failed int64) []point {
		return []point{
			{Labels: map[string]string{"connector": connector, "state": "connecting"}, Value: connecting},
			{Labels: map[string]string{"connector": connector, "state": "failed"}, Value: failed},
			{Labels: map[string]string{"connector": connector, "state": "ready"}, Value: ready},
		}
	}

	want := append(gauge("github", 0, 1, 0), gauge("slack", 1, 0, 0)...)

	if diff := cmp.Diff(want, collect(t, r)["wayfindr.connector.state"].Points); diff != "" {
		t.Errorf("first collection (-want +got):\n%s", diff)
	}

	// github changes state, so its ready series drops to 0; slack is
	// removed from the config, so its series are gone.
	set(metrics.ConnectorState{Connector: "github", State: "failed"})

	if diff := cmp.Diff(gauge("github", 0, 0, 1), collect(t, r)["wayfindr.connector.state"].Points); diff != "" {
		t.Errorf("second collection (-want +got):\n%s", diff)
	}

	// A state not among StateNames is still reported.
	set(metrics.ConnectorState{Connector: "github", State: "odd"})

	want = append(gauge("github", 0, 0, 0),
		point{Labels: map[string]string{"connector": "github", "state": "odd"}, Value: 1})
	slices.SortFunc(want, func(a, b point) int { return strings.Compare(fmt.Sprint(a.Labels), fmt.Sprint(b.Labels)) })

	if diff := cmp.Diff(want, collect(t, r)["wayfindr.connector.state"].Points); diff != "" {
		t.Errorf("third collection (-want +got):\n%s", diff)
	}
}

func TestConnectorStateNotObservedWithoutStates(t *testing.T) {
	_, r := newSink(t, metrics.Options{})

	if f, ok := collect(t, r)["wayfindr.connector.state"]; ok {
		t.Errorf("wayfindr.connector.state = %+v with nil States, want no points", f.Points)
	}
}

func TestTransitions(t *testing.T) {
	s, r := newSink(t, metrics.Options{})

	s.Transition("github", "unknown", "connecting")
	s.Transition("github", "connecting", "ready")
	s.Transition("github", "ready", "connecting")
	s.Transition("github", "connecting", "ready")

	want := []point{
		{Labels: map[string]string{"connector": "github", "from": "connecting", "to": "ready"}, Value: 2},
		{Labels: map[string]string{"connector": "github", "from": "ready", "to": "connecting"}, Value: 1},
		{Labels: map[string]string{"connector": "github", "from": "unknown", "to": "connecting"}, Value: 1},
	}

	if diff := cmp.Diff(want, collect(t, r)["wayfindr.connector.state.transitions"].Points); diff != "" {
		t.Errorf("wayfindr.connector.state.transitions (-want +got):\n%s", diff)
	}
}

func TestBuildGauge(t *testing.T) {
	_, r := newSink(t, metrics.Options{Build: metrics.Build{Version: "v1.2.3", Commit: "abc1234", Store: "sqlite"}})

	want := []point{
		{Labels: map[string]string{"version": "v1.2.3", "commit": "abc1234", "store": "sqlite"}, Value: 1},
	}

	// Constant across collections.
	for range 2 {
		if diff := cmp.Diff(want, collect(t, r)["wayfindr.build"].Points); diff != "" {
			t.Errorf("wayfindr.build (-want +got):\n%s", diff)
		}
	}
}

func TestResource(t *testing.T) {
	instance := func() map[string]string {
		reader := sdkmetric.NewManualReader()

		s, err := metrics.New(metrics.Options{Reader: reader, Build: metrics.Build{Version: "v1.2.3"}})

		if err != nil {
			t.Fatalf("New: %v", err)
		}

		defer func() { _ = s.Shutdown(context.Background()) }()

		var rm metricdata.ResourceMetrics

		if err := reader.Collect(context.Background(), &rm); err != nil {
			t.Fatalf("Collect: %v", err)
		}

		return labels(*rm.Resource.Set())
	}

	first, second := instance(), instance()

	if first["service.instance.id"] == "" || first["service.instance.id"] == second["service.instance.id"] {
		t.Errorf("service.instance.id = %q then %q, want a fresh one per Sink",
			first["service.instance.id"], second["service.instance.id"])
	}

	delete(first, "service.instance.id")

	want := map[string]string{"service.name": "wayfindr", "service.version": "v1.2.3"}

	if diff := cmp.Diff(want, first); diff != "" {
		t.Errorf("resource (-want +got):\n%s", diff)
	}
}

func TestNilSinkIsNoOp(t *testing.T) {
	var s *metrics.Sink

	s.Call(metrics.Call{Connector: "github", ErrorKind: "timeout", Duration: dur(time.Second)})
	s.Transition("github", "connecting", "ready")
	s.Searched(metrics.Search{Kind: "search", Token: "laptop", Duration: time.Second, EmbedClass: "timeout"})
	s.Synced(metrics.Sync{Connector: "github", Duration: time.Second})
	s.Refreshed("github", "ok")
	s.CallLogDropped()
	s.CallLogWrite(time.Second, true)
	s.Discard()

	if err := s.Shutdown(context.Background()); err != nil {
		t.Errorf("Shutdown on a nil Sink = %v, want nil", err)
	}
}

func TestCardinalityOverflow(t *testing.T) {
	s, r := newSink(t, metrics.Options{})

	const flood = 2500

	for i := range flood {
		s.Call(metrics.Call{Connector: fmt.Sprintf("c%d", i), Token: "laptop", Result: "ok"})
	}

	points := collect(t, r)["wayfindr.calls"].Points

	if len(points) != 2000 {
		t.Errorf("wayfindr.calls has %d series, want the limit of 2000", len(points))
	}

	var overflow []point

	for _, p := range points {
		if p.Labels["otel.metric.overflow"] == "true" {
			overflow = append(overflow, p)
		}
	}

	// 1999 label sets keep their own series; the rest share the overflow.
	want := []point{{Labels: map[string]string{"otel.metric.overflow": "true"}, Value: flood - 1999}}

	if diff := cmp.Diff(want, overflow); diff != "" {
		t.Errorf("overflow series (-want +got):\n%s", diff)
	}
}

func TestAnyLabelValueIsAccepted(t *testing.T) {
	s, r := newSink(t, metrics.Options{Detail: config.MetricsDetailed})

	for _, v := range []string{"", "\xff\xfe", strings.Repeat("x", 1<<16), "a\x00b", "unknown"} {
		s.Call(metrics.Call{Connector: v, Tool: v, Token: v, Result: v, ErrorKind: v, Duration: dur(-time.Second)})
		s.Transition(v, v, v)
	}

	collect(t, r)
}

// TestInvalidUTF8LabelsAreReplaced: the OTLP protobuf encoding refuses a
// string that is not valid UTF-8, and a counter's series is exported again
// at every interval, so a label value with bad bytes would fail every later
// export. Each run of bad bytes becomes one U+FFFD, in every label.
func TestInvalidUTF8LabelsAreReplaced(t *testing.T) {
	const bad, want = "a\xff\xfeb", "a�b"

	s, r := newSink(t, metrics.Options{
		Detail: config.MetricsDetailed,
		Build:  metrics.Build{Version: bad, Commit: bad, Store: bad},
		States: func() []metrics.ConnectorState { return []metrics.ConnectorState{{Connector: bad, State: bad}} },
	})

	s.Call(metrics.Call{Connector: bad, Tool: bad, Token: bad, Result: bad, ErrorKind: bad, Duration: dur(time.Second)})
	s.Transition(bad, bad, bad)

	got := collect(t, r)
	seen := 0

	for name, f := range got {
		var sets []map[string]string

		for _, p := range f.Points {
			sets = append(sets, p.Labels)
		}

		for _, p := range f.Hist {
			sets = append(sets, p.Labels)
		}

		for _, set := range sets {
			for k, v := range set {
				seen++

				if v != want {
					t.Errorf("%s label %s = %q, want %q", name, k, v, want)
				}
			}
		}
	}

	// calls 4 (connector, token, result, tool), duration 2, errors 2,
	// state 2, transitions 3, build 3.
	if seen != 16 {
		t.Errorf("checked %d label values, want 16", seen)
	}
}

// recordingExporter keeps the wayfindr.* families of each export.
type recordingExporter struct {
	mu      sync.Mutex
	t       *testing.T
	exports []map[string]family
}

func (e *recordingExporter) Temporality(k sdkmetric.InstrumentKind) metricdata.Temporality {
	return sdkmetric.DefaultTemporalitySelector(k)
}

func (e *recordingExporter) Aggregation(k sdkmetric.InstrumentKind) sdkmetric.Aggregation {
	return sdkmetric.DefaultAggregationSelector(k)
}

func (e *recordingExporter) Export(_ context.Context, rm *metricdata.ResourceMetrics) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.exports = append(e.exports, families(e.t, rm))

	return nil
}

func (e *recordingExporter) ForceFlush(context.Context) error { return nil }
func (e *recordingExporter) Shutdown(context.Context) error   { return nil }

func TestShutdownFlushesOnceAndIsIdempotent(t *testing.T) {
	exp := &recordingExporter{t: t}
	// The interval is long enough that only Shutdown exports.
	reader := sdkmetric.NewPeriodicReader(exp, sdkmetric.WithInterval(time.Hour))

	s, err := metrics.New(metrics.Options{Reader: reader, Logger: zerolog.Nop()})

	if err != nil {
		t.Fatalf("New: %v", err)
	}

	s.Call(metrics.Call{Connector: "github", Token: "laptop", Result: "ok"})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := s.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	if err := s.Shutdown(ctx); err != nil {
		t.Errorf("second Shutdown = %v, want nil", err)
	}

	exp.mu.Lock()
	defer exp.mu.Unlock()

	if len(exp.exports) != 1 {
		t.Fatalf("got %d exports, want the one flush at shutdown", len(exp.exports))
	}

	want := []point{{Labels: map[string]string{"connector": "github", "token": "laptop", "result": "ok"}, Value: 1}}

	if diff := cmp.Diff(want, exp.exports[0]["wayfindr.calls"].Points); diff != "" {
		t.Errorf("flushed wayfindr.calls (-want +got):\n%s", diff)
	}

	// Recording after shutdown is harmless.
	s.Call(metrics.Call{Connector: "github", Result: "ok"})
}

// TestDiscardExportsNothing: Discard stops the Sink without the final
// export Shutdown makes, and a Shutdown after it exports nothing either.
// It relies on the SDK refusing to collect under a canceled context.
func TestDiscardExportsNothing(t *testing.T) {
	exp := &recordingExporter{t: t}
	reader := sdkmetric.NewPeriodicReader(exp, sdkmetric.WithInterval(time.Hour))

	s, err := metrics.New(metrics.Options{Reader: reader, Logger: zerolog.Nop()})

	if err != nil {
		t.Fatalf("New: %v", err)
	}

	s.Call(metrics.Call{Connector: "github", Token: "laptop", Result: "ok"})
	s.Discard()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := s.Shutdown(ctx); err != nil {
		t.Errorf("Shutdown after Discard = %v, want nil", err)
	}

	exp.mu.Lock()
	defer exp.mu.Unlock()

	if len(exp.exports) != 0 {
		t.Errorf("got %d exports, want none after Discard", len(exp.exports))
	}
}

func TestNewRefusesEndpoint(t *testing.T) {
	tests := []struct {
		name     string
		endpoint string
	}{
		{name: "empty", endpoint: ""},
		{name: "no scheme", endpoint: "collector.example.com:4318"},
		{name: "other scheme", endpoint: "grpc://collector.example.com:4317"},
		{name: "no host", endpoint: "https:///v1"},
		{name: "port without a host", endpoint: "https://:4318"},
		{name: "userinfo", endpoint: "https://s3cret@collector.example.com"},
		{name: "query", endpoint: "https://collector.example.com/?api_key=secret"},
		{name: "empty query", endpoint: "https://collector.example.com/secret?"},
		{name: "fragment", endpoint: "https://collector.example.com/#x"},
		{name: "not a URL", endpoint: "https://collector example.com\x7f"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := metrics.New(metrics.Options{Endpoint: tt.endpoint, Logger: zerolog.Nop()})

			if err == nil {
				_ = s.Shutdown(context.Background())

				t.Fatalf("New(%q) succeeded, want an error", tt.endpoint)
			}

			if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "s3cret") {
				t.Errorf("error %q echoes a credential", err)
			}
		})
	}
}
