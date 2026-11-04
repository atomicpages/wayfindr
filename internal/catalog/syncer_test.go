package catalog_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/catalog"
	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/store/sqlite"
)

// lister is a stub catalog.ToolLister serving a settable tool list per
// connector. If gate is set, each ListTools call announces itself on entered
// and then waits for gate to be closed.
type lister struct {
	mu      sync.Mutex
	tools   map[string][]*mcp.Tool
	err     error
	calls   int
	entered chan struct{}
	gate    chan struct{}
}

func (l *lister) set(connector string, tools ...*mcp.Tool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.tools == nil {
		l.tools = map[string][]*mcp.Tool{}
	}
	l.tools[connector] = tools
}

func (l *lister) ListTools(ctx context.Context, connector string) ([]*mcp.Tool, error) {
	l.mu.Lock()
	l.calls++
	entered, gate := l.entered, l.gate
	l.mu.Unlock()
	if entered != nil {
		entered <- struct{}{}
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return nil, l.err
	}
	return l.tools[connector], nil
}

func (l *lister) callCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls
}

var t0 = time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)

func newSyncer(t *testing.T, l catalog.ToolLister) (*catalog.Syncer, store.Store, string) {
	t.Helper()
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "wayfindr.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	user, err := st.EnsureUser(ctx)
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	s := catalog.New(catalog.Options{
		Lister: l,
		Store:  st,
		UserID: user,
		Logger: zerolog.Nop(),
		Now:    func() time.Time { return t0 },
	})
	t.Cleanup(s.Wait)
	return s, st, user
}

func mcpTool(name, description string, params map[string]string) *mcp.Tool {
	props := map[string]any{}
	for p, d := range params {
		props[p] = map[string]any{"type": "string", "description": d}
	}
	return &mcp.Tool{
		Name:        name,
		Description: description,
		InputSchema: map[string]any{"type": "object", "properties": props},
	}
}

func sha(text string) []byte {
	sum := sha256.Sum256([]byte(text))
	return sum[:]
}

// catalogOf returns the connector's catalog as name → content hash. Nothing
// is embedded yet, so every entry is pending under any model.
func catalogOf(t *testing.T, st store.Store, user, connector string) map[string][]byte {
	t.Helper()
	tools, err := st.PendingEmbeddings(context.Background(), user, "any-model", 1000)
	if err != nil {
		t.Fatalf("PendingEmbeddings: %v", err)
	}
	got := map[string][]byte{}
	for _, tl := range tools {
		if tl.Connector == connector {
			got[tl.Name] = tl.ContentHash
		}
	}
	return got
}

func TestSyncStoresToolsWithContentHashOfEmbedText(t *testing.T) {
	l := &lister{}
	l.set("linear", mcpTool("create_issue", "Creates an issue.", map[string]string{"title": "Issue title"}))
	s, st, user := newSyncer(t, l)
	ctx := context.Background()

	if err := s.Sync(ctx, "linear"); err != nil {
		t.Fatalf("Sync: %v", err)
	}

	got, err := st.GetTool(ctx, user, "linear", "create_issue")
	if err != nil {
		t.Fatalf("GetTool: %v", err)
	}
	want := store.Tool{
		Connector:   "linear",
		Name:        "create_issue",
		Description: "Creates an issue.",
		Params:      []store.Param{{Name: "title", Description: "Issue title"}},
		ContentHash: sha("linear.create_issue\n\nCreates an issue.\ntitle: Issue title\n"),
	}
	got.Definition = nil
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("GetTool (-want +got):\n%s", diff)
	}
	rec, err := st.LastSync(ctx, user, "linear")
	if err != nil {
		t.Fatalf("LastSync: %v", err)
	}
	if diff := cmp.Diff(store.SyncRecord{At: t0}, rec, cmp.Comparer(time.Time.Equal)); diff != "" {
		t.Errorf("LastSync (-want +got):\n%s", diff)
	}
}

func TestSyncReconcilesUpstreamChanges(t *testing.T) {
	l := &lister{}
	keep := mcpTool("list_issues", "Lists issues.", map[string]string{"team": "Team key"})
	l.set("linear",
		keep,
		mcpTool("create_issue", "Creates an issue.", nil),
		mcpTool("delete_issue", "Deletes an issue.", nil),
	)
	s, st, user := newSyncer(t, l)
	ctx := context.Background()
	if err := s.Sync(ctx, "linear"); err != nil {
		t.Fatalf("first Sync: %v", err)
	}
	before := catalogOf(t, st, user, "linear")

	l.set("linear",
		keep, // unchanged
		mcpTool("create_issue", "Creates a new issue.", nil), // changed
		mcpTool("archive_issue", "Archives an issue.", nil),  // added
		// delete_issue removed
	)
	if err := s.Sync(ctx, "linear"); err != nil {
		t.Fatalf("second Sync: %v", err)
	}

	want := map[string][]byte{
		"list_issues":   sha("linear.list_issues\n\nLists issues.\nteam: Team key\n"),
		"create_issue":  sha("linear.create_issue\n\nCreates a new issue.\n"),
		"archive_issue": sha("linear.archive_issue\n\nArchives an issue.\n"),
	}
	after := catalogOf(t, st, user, "linear")
	if diff := cmp.Diff(want, after); diff != "" {
		t.Errorf("catalog after resync (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(before["list_issues"], after["list_issues"]); diff != "" {
		t.Errorf("unchanged tool's hash changed (-before +after):\n%s", diff)
	}
}

func TestSyncFailureIsRecordedAndKeepsCatalog(t *testing.T) {
	l := &lister{}
	l.set("linear", mcpTool("list_issues", "Lists issues.", nil))
	s, st, user := newSyncer(t, l)
	ctx := context.Background()
	if err := s.Sync(ctx, "linear"); err != nil {
		t.Fatalf("first Sync: %v", err)
	}

	upstreamErr := errors.New("connection refused")
	l.mu.Lock()
	l.err = upstreamErr
	l.mu.Unlock()
	if err := s.Sync(ctx, "linear"); !errors.Is(err, upstreamErr) {
		t.Fatalf("Sync error = %v, want it to wrap %v", err, upstreamErr)
	}

	if got := catalogOf(t, st, user, "linear"); len(got) != 1 {
		t.Errorf("catalog after failed sync has %d tools, want the 1 from before", len(got))
	}
	rec, err := st.LastSync(ctx, user, "linear")
	if err != nil {
		t.Fatalf("LastSync: %v", err)
	}
	if rec.Error == "" {
		t.Error("LastSync.Error is empty after a failed sync")
	}
}

func TestConcurrentSyncsCoalesceIntoOneRerun(t *testing.T) {
	l := &lister{entered: make(chan struct{}, 10), gate: make(chan struct{})}
	l.set("linear", mcpTool("v1", "first", nil))
	s, st, user := newSyncer(t, l)
	ctx := context.Background()

	errs := make(chan error, 4)
	go func() { errs <- s.Sync(ctx, "linear") }()
	<-l.entered // the first sync is inside ListTools

	// Three more requests arrive while it runs; the upstream changes too.
	l.set("linear", mcpTool("v2", "second", nil))
	for range 3 {
		go func() { errs <- s.Sync(ctx, "linear") }()
	}
	s.Request(ctx, "linear")
	// Release the first run only once all three callers wait on the rerun.
	waitFor(t, func() bool { return catalog.Waiters(s, "linear") == 3 })
	close(l.gate)

	for range 4 {
		if err := <-errs; err != nil {
			t.Errorf("Sync: %v", err)
		}
	}
	if got := l.callCount(); got != 2 {
		t.Errorf("ListTools calls = %d, want 2 (one run plus one coalesced rerun)", got)
	}
	var names []string
	for n := range catalogOf(t, st, user, "linear") {
		names = append(names, n)
	}
	sort.Strings(names)
	if diff := cmp.Diff([]string{"v2"}, names); diff != "" {
		t.Errorf("catalog after rerun (-want +got):\n%s", diff)
	}
}

func TestRequestSyncsInTheBackground(t *testing.T) {
	l := &lister{}
	l.set("github", mcpTool("search_code", "Searches code.", nil))
	s, st, user := newSyncer(t, l)

	s.Request(context.Background(), "github")
	s.Wait()

	if got := catalogOf(t, st, user, "github"); len(got) != 1 {
		t.Errorf("catalog after Request has %d tools, want 1", len(got))
	}
}

func TestEmbedPendingIsANoOpUntilEmbeddingsLand(t *testing.T) {
	s, _, _ := newSyncer(t, &lister{})
	if err := s.EmbedPending(context.Background()); err != nil {
		t.Errorf("EmbedPending: %v", err)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met within 5s")
		}
		time.Sleep(time.Millisecond)
	}
}
