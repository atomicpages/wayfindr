package gateway_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/atomicpages/wayfindr/internal/clienttoken"
	"github.com/atomicpages/wayfindr/internal/gateway"
	"github.com/atomicpages/wayfindr/internal/testutil/fakeupstream"
)

// outcomes is a gateway.Options.OnSearched that keeps what it is told.
type outcomes struct {
	mu  sync.Mutex
	got []gateway.SearchOutcome
}

func (o *outcomes) record(s gateway.SearchOutcome) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.got = append(o.got, s)
}

// count is how many outcomes have been reported since the last only.
func (o *outcomes) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()

	return len(o.got)
}

// enteringEmbedder is a provider that signals its first request, then
// blocks until its context ends.
type enteringEmbedder struct {
	entered chan struct{}
	once    sync.Once
}

func (*enteringEmbedder) ModelID() string { return "m1" }

func (*enteringEmbedder) Model() string { return "entering" }

func (e *enteringEmbedder) Embed(ctx context.Context, _ []string) ([][]float32, error) {
	e.once.Do(func() { close(e.entered) })
	<-ctx.Done()

	return nil, ctx.Err()
}

// delayedEmbedder is a provider that takes d before each answer.
type delayedEmbedder struct {
	*conceptEmbedder
	d time.Duration
}

func (e delayedEmbedder) Embed(ctx context.Context, inputs []string) ([][]float32, error) {
	time.Sleep(e.d)

	return e.conceptEmbedder.Embed(ctx, inputs)
}

// only is the one outcome reported since the last call; it fails the test
// unless there is exactly one.
func (o *outcomes) only(t *testing.T) gateway.SearchOutcome {
	t.Helper()
	o.mu.Lock()
	defer o.mu.Unlock()

	if len(o.got) != 1 {
		t.Fatalf("OnSearched fired %d times, want 1: %+v", len(o.got), o.got)
	}

	s := o.got[0]
	o.got = nil

	return s
}

func TestOnSearchedReportsEachReturnPathOnce(t *testing.T) {
	var o outcomes
	e := newEnvWith(t, envOptions{
		fakes:   map[string][]fakeupstream.Option{"linear": {fakeupstream.WithTools(createIssue())}},
		gateway: gateway.Options{OnSearched: o.record},
	})
	cs := connect(t, e.url, fakeupstream.V20251125)
	// No-connector token: its allowlist is empty.
	none := connectHeaders(t, e.url, fakeupstream.V20251125, scopedToken())

	tests := []struct {
		name string
		run  func()
		want gateway.SearchOutcome
	}{
		{
			name: "search",
			run:  func() { search(t, cs, map[string]any{"query": "issue"}) },
			want: gateway.SearchOutcome{Kind: gateway.SearchText, Token: clienttoken.DefaultName, Mode: gateway.EmbedOff, Results: 1},
		},
		{
			name: "brief search with no match",
			run:  func() { search(t, cs, map[string]any{"query": "zzzqqq", "detail": "brief"}) },
			want: gateway.SearchOutcome{Kind: gateway.SearchText, Token: clienttoken.DefaultName, Mode: gateway.EmbedOff},
		},
		{
			name: "validation error",
			run:  func() { call(t, cs, "search_tools", map[string]any{"size": -1}) },
			want: gateway.SearchOutcome{Kind: gateway.SearchText, Token: clienttoken.DefaultName, Err: true},
		},
		{
			name: "names lookup",
			run:  func() { search(t, cs, map[string]any{"names": []string{"linear.create_issue", "linear.nope"}}) },
			want: gateway.SearchOutcome{Kind: gateway.SearchNames, Token: clienttoken.DefaultName, Results: 1},
		},
		{
			name: "names lookup finding none",
			run:  func() { call(t, cs, "search_tools", map[string]any{"names": []string{"linear.nope"}}) },
			want: gateway.SearchOutcome{Kind: gateway.SearchNames, Token: clienttoken.DefaultName, Err: true},
		},
		{
			name: "names lookup refused",
			run:  func() { call(t, cs, "search_tools", map[string]any{"names": []string{"a.b"}, "query": "x"}) },
			want: gateway.SearchOutcome{Kind: gateway.SearchNames, Token: clienttoken.DefaultName, Err: true},
		},
		{
			name: "empty allowlist",
			run:  func() { search(t, none, map[string]any{"query": "issue"}) },
			want: gateway.SearchOutcome{Kind: gateway.SearchText, Token: "nightly"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.run()
			got := o.only(t)

			// Duration isn't checked here: a fast search can measure 0 on
			// Windows, whose monotonic clock is coarse. The timeout case of
			// TestOnSearchedReportsTheQueryEmbedding pins that it is measured.
			if diff := cmp.Diff(tt.want, got, cmpopts.IgnoreFields(gateway.SearchOutcome{}, "Duration")); diff != "" {
				t.Errorf("outcome (-want +got):\n%s", diff)
			}
		})
	}
}

func TestOnSearchedReportsTheQueryEmbedding(t *testing.T) {
	ignore := cmpopts.IgnoreFields(gateway.SearchOutcome{}, "Duration", "Token", "Results")

	t.Run("a cache hit costs no provider time", func(t *testing.T) {
		var o outcomes
		e := newConceptEmbedder("m1")
		// The provider takes 20ms, longer than one tick of Windows' coarse
		// clock, so the miss's provider time can't measure 0.
		cs := hybridEnv(t, e, gateway.Options{Embedder: delayedEmbedder{e, 20 * time.Millisecond}, OnSearched: o.record})

		search(t, cs, map[string]any{"query": "broadcast"})
		miss := o.only(t)

		if miss.Mode != gateway.EmbedOn || miss.EmbedDuration <= 0 || miss.EmbedClass != "" {
			t.Errorf("first search = %+v, want mode on with a provider duration", miss)
		}

		search(t, cs, map[string]any{"query": "broadcast"})

		if diff := cmp.Diff(gateway.SearchOutcome{Kind: gateway.SearchText, Mode: gateway.EmbedOn}, o.only(t), ignore); diff != "" {
			t.Errorf("cache hit (-want +got):\n%s", diff)
		}
	})

	t.Run("a timeout", func(t *testing.T) {
		var o outcomes
		cs := hybridEnv(t, newConceptEmbedder("m1"), gateway.Options{
			Embedder: &slowEmbedder{}, EmbedTimeout: 20 * time.Millisecond, OnSearched: o.record,
		})

		search(t, cs, map[string]any{"query": "broadcast"})
		got := o.only(t)

		if got.EmbedDuration < 20*time.Millisecond {
			t.Errorf("EmbedDuration = %v, want at least the 20ms deadline", got.EmbedDuration)
		}

		// The embed runs inside the search, so the search's timer is wired
		// if Duration covers it.
		if got.Duration < got.EmbedDuration {
			t.Errorf("Duration = %v, want at least EmbedDuration %v", got.Duration, got.EmbedDuration)
		}

		got.EmbedDuration = 0

		if diff := cmp.Diff(gateway.SearchOutcome{Kind: gateway.SearchText, Mode: gateway.EmbedFailed, EmbedClass: gateway.EmbedTimeout}, got, ignore); diff != "" {
			t.Errorf("timeout (-want +got):\n%s", diff)
		}
	})

	t.Run("a client that disconnects is not a provider failure", func(t *testing.T) {
		var o outcomes
		e := &enteringEmbedder{entered: make(chan struct{})}
		cs := hybridEnv(t, newConceptEmbedder("m1"), gateway.Options{Embedder: e, OnSearched: o.record})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		done := make(chan struct{})

		go func() {
			defer close(done)
			_, _ = cs.CallTool(ctx, &mcp.CallToolParams{Name: "search_tools", Arguments: map[string]any{"query": "broadcast"}})
		}()

		<-e.entered
		cancel()
		<-done

		// The handler may still be finishing when the client's call returns.
		for deadline := time.Now().Add(5 * time.Second); o.count() == 0; {
			if time.Now().After(deadline) {
				t.Fatal("OnSearched never fired after a client disconnect")
			}

			time.Sleep(5 * time.Millisecond)
		}

		got := o.only(t)

		if got.Mode != gateway.EmbedFailed || got.EmbedClass != "" {
			t.Errorf("outcome after a client disconnect = %+v, want mode failed and no embed class", got)
		}
	})

	t.Run("a provider error", func(t *testing.T) {
		var o outcomes
		cs := hybridEnv(t, newConceptEmbedder("m1"), gateway.Options{Embedder: failingEmbedder{}, OnSearched: o.record})

		search(t, cs, map[string]any{"query": "broadcast"})
		got := o.only(t)
		got.EmbedDuration = 0

		if diff := cmp.Diff(gateway.SearchOutcome{Kind: gateway.SearchText, Mode: gateway.EmbedFailed, EmbedClass: gateway.EmbedProvider}, got, ignore); diff != "" {
			t.Errorf("provider error (-want +got):\n%s", diff)
		}
	})
}

func TestOnSearchedNamesAScopedToken(t *testing.T) {
	var o outcomes
	e := newEnvWith(t, envOptions{
		fakes:   map[string][]fakeupstream.Option{"linear": {fakeupstream.WithTools(createIssue())}},
		gateway: gateway.Options{OnSearched: o.record},
	})
	cs := connectHeaders(t, e.url, fakeupstream.V20251125, scopedToken("linear"))

	search(t, cs, map[string]any{"query": "issue"})

	if got := o.only(t); got.Token != "nightly" || got.Results != 1 {
		t.Errorf("outcome = %+v, want token nightly and 1 result", got)
	}
}
