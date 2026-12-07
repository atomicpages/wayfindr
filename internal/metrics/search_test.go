package metrics_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/metrics"
)

// The tests in this file cover the M2 instruments: searches, catalog syncs,
// the catalog gauges, and token refreshes.

func TestSearchInstruments(t *testing.T) {
	s, r := newSink(t, metrics.Options{})

	s.Searched(metrics.Search{
		Kind: "search", Token: "laptop", Mode: "on", Results: 3,
		Duration: 30 * time.Millisecond, EmbedDuration: 20 * time.Millisecond,
	})
	s.Searched(metrics.Search{
		Kind: "search", Token: "laptop", Mode: "failed", Results: 0,
		Duration: 600 * time.Millisecond, EmbedDuration: 500 * time.Millisecond, EmbedClass: "timeout", Err: true,
	})
	s.Searched(metrics.Search{Kind: "names", Token: "ci", Results: 120, Duration: time.Millisecond})

	got := collect(t, r)

	wantSearches := []point{
		{Labels: map[string]string{"token": "ci", "kind": "names", "mode": "none", "result": "ok"}, Value: 1},
		{Labels: map[string]string{"token": "laptop", "kind": "search", "mode": "failed", "result": "error"}, Value: 1},
		{Labels: map[string]string{"token": "laptop", "kind": "search", "mode": "on", "result": "ok"}, Value: 1},
	}

	if diff := cmp.Diff(wantSearches, got["wayfindr.searches"].Points); diff != "" {
		t.Errorf("wayfindr.searches (-want +got):\n%s", diff)
	}

	edges := []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}
	wantDuration := []histPoint{
		{
			Labels: map[string]string{"kind": "names"}, Count: 1, Bounds: edges,
			Buckets: []uint64{1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		},
		{
			Labels: map[string]string{"kind": "search"}, Count: 2, Bounds: edges,
			Buckets: []uint64{0, 0, 0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0, 0},
		},
	}

	if diff := cmp.Diff(wantDuration, got["wayfindr.search.duration"].Hist); diff != "" {
		t.Errorf("wayfindr.search.duration (-want +got):\n%s", diff)
	}

	// 3 and 120 tools: the edges are inclusive upper bounds. The failed
	// search has no result count, so it is not recorded as a 0.
	wantResults := []histPoint{{
		Labels: map[string]string{}, Count: 2,
		Bounds:  []float64{0, 1, 2, 5, 10, 20, 50, 100},
		Buckets: []uint64{0, 0, 0, 1, 0, 0, 0, 0, 1},
	}}

	if diff := cmp.Diff(wantResults, got["wayfindr.search.results"].Hist); diff != "" {
		t.Errorf("wayfindr.search.results (-want +got):\n%s", diff)
	}

	// Two searches had provider time: 20ms and 500ms.
	wantEmbed := []histPoint{{
		Labels: map[string]string{}, Count: 2, Bounds: edges,
		Buckets: []uint64{0, 0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0, 0, 0},
	}}

	if diff := cmp.Diff(wantEmbed, got["wayfindr.search.embed.duration"].Hist); diff != "" {
		t.Errorf("wayfindr.search.embed.duration (-want +got):\n%s", diff)
	}

	wantErrors := []point{{Labels: map[string]string{"class": "timeout"}, Value: 1}}

	if diff := cmp.Diff(wantErrors, got["wayfindr.search.embed.errors"].Points); diff != "" {
		t.Errorf("wayfindr.search.embed.errors (-want +got):\n%s", diff)
	}
}

// A names lookup that finds nothing is a real zero and is recorded.
func TestSearchResultsRecordsAnEmptyNamesLookup(t *testing.T) {
	s, r := newSink(t, metrics.Options{})

	s.Searched(metrics.Search{Kind: "names", Token: "ci", Results: 0, Duration: time.Millisecond})

	got := collect(t, r)["wayfindr.search.results"].Hist

	if len(got) != 1 || got[0].Count != 1 || got[0].Buckets[0] != 1 {
		t.Errorf("wayfindr.search.results = %+v, want one point in the 0 bucket", got)
	}
}

func TestSearchEmbedMetricsSkippedWhenThereIsNothingToRecord(t *testing.T) {
	s, r := newSink(t, metrics.Options{})

	// A cache hit: no provider time, no failure.
	s.Searched(metrics.Search{Kind: "search", Token: "laptop", Mode: "on", Results: 1, Duration: time.Millisecond})

	got := collect(t, r)

	for _, name := range []string{"wayfindr.search.embed.duration", "wayfindr.search.embed.errors"} {
		if f, ok := got[name]; ok {
			t.Errorf("%s = %+v, want no points", name, f)
		}
	}

	if len(got["wayfindr.searches"].Points) != 1 {
		t.Errorf("wayfindr.searches = %+v, want the search counted", got["wayfindr.searches"].Points)
	}
}

func TestEmbedErrorsOnlyWithAClass(t *testing.T) {
	s, r := newSink(t, metrics.Options{})

	s.Searched(metrics.Search{Kind: "search", Token: "laptop", Mode: "on", Duration: time.Millisecond, EmbedDuration: time.Millisecond})

	if f, ok := collect(t, r)["wayfindr.search.embed.errors"]; ok {
		t.Fatalf("wayfindr.search.embed.errors = %+v after a search without a class, want no points", f.Points)
	}

	s.Searched(metrics.Search{Kind: "search", Token: "laptop", Mode: "failed", EmbedClass: "provider"})
	s.Searched(metrics.Search{Kind: "search", Token: "laptop", Mode: "failed", EmbedClass: "provider"})

	want := []point{{Labels: map[string]string{"class": "provider"}, Value: 2}}

	if diff := cmp.Diff(want, collect(t, r)["wayfindr.search.embed.errors"].Points); diff != "" {
		t.Errorf("wayfindr.search.embed.errors (-want +got):\n%s", diff)
	}
}

func TestSyncInstruments(t *testing.T) {
	s, r := newSink(t, metrics.Options{})

	s.Synced(metrics.Sync{Connector: "github", Duration: 80 * time.Millisecond})
	s.Synced(metrics.Sync{Connector: "github", Duration: 2 * time.Second, Err: true})
	s.Synced(metrics.Sync{Connector: "unknown", Duration: time.Second})

	got := collect(t, r)

	wantSyncs := []point{
		{Labels: map[string]string{"connector": "github", "result": "error"}, Value: 1},
		{Labels: map[string]string{"connector": "github", "result": "ok"}, Value: 1},
		{Labels: map[string]string{"connector": "unknown", "result": "ok"}, Value: 1},
	}

	if diff := cmp.Diff(wantSyncs, got["wayfindr.catalog.syncs"].Points); diff != "" {
		t.Errorf("wayfindr.catalog.syncs (-want +got):\n%s", diff)
	}

	// The call.duration edges.
	edges := []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300}
	wantDuration := []histPoint{
		{
			Labels: map[string]string{"connector": "github"}, Count: 2, Bounds: edges,
			Buckets: []uint64{0, 0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0},
		},
		{
			Labels: map[string]string{"connector": "unknown"}, Count: 1, Bounds: edges,
			Buckets: []uint64{0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0},
		},
	}

	if diff := cmp.Diff(wantDuration, got["wayfindr.catalog.sync.duration"].Hist); diff != "" {
		t.Errorf("wayfindr.catalog.sync.duration (-want +got):\n%s", diff)
	}
}

func TestRefreshes(t *testing.T) {
	s, r := newSink(t, metrics.Options{})

	s.Refreshed("linear", "ok")
	s.Refreshed("linear", "ok")
	s.Refreshed("linear", "failed")
	s.Refreshed("unknown", "lost")

	want := []point{
		{Labels: map[string]string{"connector": "linear", "outcome": "failed"}, Value: 1},
		{Labels: map[string]string{"connector": "linear", "outcome": "ok"}, Value: 2},
		{Labels: map[string]string{"connector": "unknown", "outcome": "lost"}, Value: 1},
	}

	if diff := cmp.Diff(want, collect(t, r)["wayfindr.token.refreshes"].Points); diff != "" {
		t.Errorf("wayfindr.token.refreshes (-want +got):\n%s", diff)
	}
}

func TestCatalogToolsGaugeFollowsTools(t *testing.T) {
	var tools atomic.Pointer[map[string]int]

	set := func(m map[string]int) { tools.Store(&m) }

	set(map[string]int{"github": 12, "slack": 3})

	_, r := newSink(t, metrics.Options{Tools: func() map[string]int { return *tools.Load() }})

	want := []point{
		{Labels: map[string]string{"connector": "github"}, Value: 12},
		{Labels: map[string]string{"connector": "slack"}, Value: 3},
	}

	if diff := cmp.Diff(want, collect(t, r)["wayfindr.catalog.tools"].Points); diff != "" {
		t.Errorf("wayfindr.catalog.tools (-want +got):\n%s", diff)
	}

	// A connector that is gone leaves the gauge: the series ends rather than
	// holding its last value.
	set(map[string]int{"github": 14})

	want = []point{{Labels: map[string]string{"connector": "github"}, Value: 14}}

	if diff := cmp.Diff(want, collect(t, r)["wayfindr.catalog.tools"].Points); diff != "" {
		t.Errorf("wayfindr.catalog.tools after slack was removed (-want +got):\n%s", diff)
	}
}

func TestCatalogToolsNotObservedWithoutTools(t *testing.T) {
	_, r := newSink(t, metrics.Options{})

	if f, ok := collect(t, r)["wayfindr.catalog.tools"]; ok {
		t.Errorf("wayfindr.catalog.tools = %+v without Tools, want no points", f.Points)
	}
}

func TestPendingGauge(t *testing.T) {
	var (
		count atomic.Int64
		ok    atomic.Bool
	)

	count.Store(42)
	ok.Store(true)

	_, r := newSink(t, metrics.Options{
		Pending: func(context.Context) (int64, bool) { return count.Load(), ok.Load() },
	})

	got := collect(t, r)["wayfindr.catalog.embed.pending"]

	if diff := cmp.Diff([]point{{Labels: map[string]string{}, Value: 42}}, got.Points); diff != "" {
		t.Errorf("wayfindr.catalog.embed.pending (-want +got):\n%s", diff)
	}

	if got.Unit != "" || got.Description == "" {
		t.Errorf("wayfindr.catalog.embed.pending unit %q, description %q; want no unit and a description", got.Unit, got.Description)
	}

	// Not observable now (no embedder, or the read failed): no point, not a
	// zero that would read as "all embedded".
	ok.Store(false)

	if f, found := collect(t, r)["wayfindr.catalog.embed.pending"]; found {
		t.Errorf("wayfindr.catalog.embed.pending = %+v when not observable, want no points", f.Points)
	}
}

func TestPendingThatBlocksPastItsBoundDoesNotHangCollect(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })

	// The read ignores its context, the worst case: the collection must
	// still end at the bound (half the 100ms timeout).
	_, r := newSink(t, metrics.Options{
		Timeout: 100 * time.Millisecond,
		Pending: func(context.Context) (int64, bool) {
			<-release

			return 1, true
		},
	})

	done := make(chan map[string]family, 1)

	go func() { done <- collect(t, r) }()

	select {
	case got := <-done:
		if f, ok := got["wayfindr.catalog.embed.pending"]; ok {
			t.Errorf("wayfindr.catalog.embed.pending = %+v after a read past its bound, want no points", f.Points)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Collect hung on a pending read that blocks")
	}
}

// A read that outlives its bound is still running at the next collection,
// which starts no second read.
func TestPendingReadIsNotStartedWhileOneIsInFlight(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })

	var reads atomic.Int32

	_, r := newSink(t, metrics.Options{
		Timeout: 100 * time.Millisecond,
		Pending: func(context.Context) (int64, bool) {
			reads.Add(1)
			<-release

			return 1, true
		},
	})

	for range 3 {
		if f, ok := collect(t, r)["wayfindr.catalog.embed.pending"]; ok {
			t.Errorf("wayfindr.catalog.embed.pending = %+v while a read blocks, want no points", f.Points)
		}
	}

	if got := reads.Load(); got != 1 {
		t.Errorf("pending reads started = %d over 3 collections, want 1", got)
	}
}

func TestPendingReadGetsABoundedContext(t *testing.T) {
	deadline := make(chan time.Duration, 1)

	_, r := newSink(t, metrics.Options{
		Timeout: 400 * time.Millisecond,
		Pending: func(ctx context.Context) (int64, bool) {
			d, has := ctx.Deadline()

			if !has {
				deadline <- -1

				return 0, false
			}

			deadline <- time.Until(d)

			return 0, false
		},
	})

	collect(t, r)

	if d := <-deadline; d <= 0 || d > 200*time.Millisecond {
		t.Errorf("pending ctx deadline in %v, want within half of the 400ms timeout", d)
	}
}
