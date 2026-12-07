package metrics_test

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/metrics"
)

// The tests in this file cover the instruments of the daemon's own health:
// the connector warnings gauge, and the call log's queue, drops, and write
// time.

func TestWarningsGaugeIsOneForActiveCodesAndZeroForTheRest(t *testing.T) {
	var (
		mu     sync.Mutex
		active []metrics.Warning
		ran    bool
	)

	set := func(checked bool, w ...metrics.Warning) {
		mu.Lock()
		defer mu.Unlock()

		ran, active = checked, w
	}

	_, r := newSink(t, metrics.Options{
		WarningCodes: []string{"no_refresh", "refresh_expiring", "stuck"},
		States: func() []metrics.ConnectorState {
			return []metrics.ConnectorState{{Connector: "github"}, {Connector: "slack"}}
		},
		Warnings: func() ([]metrics.Warning, bool) {
			mu.Lock()
			defer mu.Unlock()

			return slices.Clone(active), ran
		},
	})

	// Before the first check there is nothing to report.
	if f, ok := collect(t, r)["wayfindr.health.warnings"]; ok {
		t.Fatalf("wayfindr.health.warnings = %+v before the first check, want no points", f.Points)
	}

	// Points come back sorted by their labels, not by connector.
	sorted := func(ps ...[]point) []point {
		out := slices.Concat(ps...)
		slices.SortFunc(out, func(a, b point) int { return strings.Compare(fmt.Sprint(a.Labels), fmt.Sprint(b.Labels)) })

		return out
	}

	gauge := func(connector string, noRefresh, expiring, stuck int64) []point {
		return []point{
			{Labels: map[string]string{"connector": connector, "code": "no_refresh"}, Value: noRefresh},
			{Labels: map[string]string{"connector": connector, "code": "refresh_expiring"}, Value: expiring},
			{Labels: map[string]string{"connector": connector, "code": "stuck"}, Value: stuck},
		}
	}

	set(true, metrics.Warning{Connector: "github", Code: "refresh_expiring"})

	want := sorted(gauge("github", 0, 1, 0), gauge("slack", 0, 0, 0))

	if diff := cmp.Diff(want, collect(t, r)["wayfindr.health.warnings"].Points); diff != "" {
		t.Errorf("with one active warning (-want +got):\n%s", diff)
	}

	// The warning clears: its series drops to 0 instead of vanishing.
	set(true)

	want = sorted(gauge("github", 0, 0, 0), gauge("slack", 0, 0, 0))

	if diff := cmp.Diff(want, collect(t, r)["wayfindr.health.warnings"].Points); diff != "" {
		t.Errorf("after it cleared (-want +got):\n%s", diff)
	}

	// A code not among WarningCodes is still reported, as 1.
	set(true, metrics.Warning{Connector: "slack", Code: "odd"})

	want = sorted(gauge("github", 0, 0, 0), gauge("slack", 0, 0, 0),
		[]point{{Labels: map[string]string{"connector": "slack", "code": "odd"}, Value: 1}})

	if diff := cmp.Diff(want, collect(t, r)["wayfindr.health.warnings"].Points); diff != "" {
		t.Errorf("with an unknown code (-want +got):\n%s", diff)
	}
}

func TestWarningsGaugeNotObservedWithoutWarnings(t *testing.T) {
	_, r := newSink(t, metrics.Options{WarningCodes: []string{"stuck"}})

	if f, ok := collect(t, r)["wayfindr.health.warnings"]; ok {
		t.Errorf("wayfindr.health.warnings = %+v with nil Warnings, want no points", f.Points)
	}
}

func TestCallLogQueueGaugeReadsQueue(t *testing.T) {
	var n atomic.Int64

	_, r := newSink(t, metrics.Options{Queue: func() int { return int(n.Load()) }})

	n.Store(3)

	f := collect(t, r)["wayfindr.calllog.queue"]
	want := []point{{Labels: map[string]string{}, Value: 3}}

	if diff := cmp.Diff(want, f.Points); diff != "" {
		t.Errorf("queue at 3 (-want +got):\n%s", diff)
	}

	if f.Unit != "{call}" {
		t.Errorf("queue unit = %q, want {call}", f.Unit)
	}

	n.Store(0)

	want = []point{{Labels: map[string]string{}, Value: 0}}

	if diff := cmp.Diff(want, collect(t, r)["wayfindr.calllog.queue"].Points); diff != "" {
		t.Errorf("queue at 0 (-want +got):\n%s", diff)
	}
}

func TestCallLogQueueNotObservedWithoutQueue(t *testing.T) {
	_, r := newSink(t, metrics.Options{})

	if f, ok := collect(t, r)["wayfindr.calllog.queue"]; ok {
		t.Errorf("wayfindr.calllog.queue = %+v with nil Queue, want no points", f.Points)
	}
}

func TestCallLogDroppedCounts(t *testing.T) {
	s, r := newSink(t, metrics.Options{})

	if f, ok := collect(t, r)["wayfindr.calllog.dropped"]; ok {
		t.Fatalf("wayfindr.calllog.dropped = %+v before any drop, want no points", f.Points)
	}

	s.CallLogDropped()
	s.CallLogDropped()

	f := collect(t, r)["wayfindr.calllog.dropped"]
	want := []point{{Labels: map[string]string{}, Value: 2}}

	if diff := cmp.Diff(want, f.Points); diff != "" {
		t.Errorf("wayfindr.calllog.dropped (-want +got):\n%s", diff)
	}

	if f.Unit != "{call}" {
		t.Errorf("dropped unit = %q, want {call}", f.Unit)
	}
}

func TestCallLogWriteDurationByResult(t *testing.T) {
	s, r := newSink(t, metrics.Options{})

	s.CallLogWrite(3*time.Millisecond, false)
	s.CallLogWrite(2*time.Second, true)

	edges := []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}
	f := collect(t, r)["wayfindr.calllog.write.duration"]
	want := []histPoint{
		{
			Labels: map[string]string{"result": "error"}, Count: 1, Bounds: edges,
			Buckets: []uint64{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0},
		},
		{
			Labels: map[string]string{"result": "ok"}, Count: 1, Bounds: edges,
			Buckets: []uint64{0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		},
	}

	if diff := cmp.Diff(want, f.Hist); diff != "" {
		t.Errorf("wayfindr.calllog.write.duration (-want +got):\n%s", diff)
	}

	if f.Unit != "s" {
		t.Errorf("write duration unit = %q, want s", f.Unit)
	}
}
