package daemon

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/catalog"
	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/store/sqlite"
)

// The daemon's seams can't reach the writer's own behaviour, so these are
// internal tests: the store is opened inside the daemon, so no test
// through the public interface can hold the writer, overflow its queue,
// or hand it a detail the daemon would never build. What a sync writes,
// and what the prunes take, is covered through the daemon by the tests
// of events_test.go.

// logBuffer is a buffer safe for the writer's concurrent log writes.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

// testStore is a SQLite store in a temporary directory and its local user.
func testStore(t *testing.T) (store.Store, string) {
	t.Helper()
	st, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "wayfindr.db"))

	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() { _ = st.Close() })

	user, err := st.EnsureUser(context.Background())

	if err != nil {
		t.Fatal(err)
	}

	return st, user
}

// eventLogOver is an event log writing to st for user, on the system
// clock, keeping what it logs in the returned buffer.
func eventLogOver(t *testing.T, st store.Store, user string, retention time.Duration) (*eventLog, *logBuffer) {
	t.Helper()
	logs := &logBuffer{}

	return newEventLog(st, user, systemClock{}, retention, zerolog.New(logs).Level(zerolog.DebugLevel)), logs
}

// storedEvents lists the user's events as the store has them.
func storedEvents(t *testing.T, st store.Store, user string) []store.Event {
	t.Helper()
	events, err := st.ListEvents(context.Background(), store.EventFilter{UserID: user, Limit: 2 * eventQueue})

	if err != nil {
		t.Fatal(err)
	}

	return events
}

// storedCount is how many events the user has.
func storedCount(t *testing.T, st store.Store, user string) int {
	t.Helper()

	return len(storedEvents(t, st, user))
}

// asQueued is stored events as a test compares them with what it queued:
// by subject, since the store lists a burst recorded in one instant in an
// order of its own, and without the ids the store mints and the instants
// the clock gave.
func asQueued(events []store.Event) []store.Event {
	sorted := slices.Clone(events)
	slices.SortFunc(sorted, func(a, b store.Event) int { return strings.Compare(a.Subject, b.Subject) })

	for i := range sorted {
		sorted[i].ID, sorted[i].At = "", time.Time{}
	}

	return sorted
}

// runUntil runs l until the returned stop is called, which waits for it
// to return.
func runUntil(l *eventLog) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		defer close(done)
		l.run(ctx)
	}()

	return func() {
		cancel()
		<-done
	}
}

// waitFor fails the test unless ok holds within waitLimit.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(waitLimit)

	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("%s within %s", what, waitLimit)
		}

		time.Sleep(5 * time.Millisecond)
	}
}

// waitForLog is waitFor, with the writer's log in the failure message: a
// wait that fails while the writer was meant to have written is explained by
// what it said, its "record events" line with the store's error included.
func waitForLog(t *testing.T, logs *logBuffer, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(waitLimit)

	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("%s within %s; the writer said:\n%s", what, waitLimit, logs.String())
		}

		time.Sleep(5 * time.Millisecond)
	}
}

// secretEvent is an event of a kind the daemon does not build yet, named
// by subject: a row for the writer to carry.
func secretEvent(subject string) store.Event {
	return store.Event{Kind: store.EventSecretSet, Subject: subject}
}

// TestEventLogRecordsABurstUpToTheQueueAndReportsTheRestOnce (ADR 0027,
// The writer): one sync of a large connector is a burst. With no writer
// draining the queue, a burst past the queue's depth queues the first
// eventQueue events and drops the rest without blocking the code that
// made them; once the writer runs, it stores what was queued and reports
// the drops in one line.
func TestEventLogRecordsABurstUpToTheQueueAndReportsTheRestOnce(t *testing.T) {
	st, user := testStore(t)
	l, logs := eventLogOver(t, st, user, time.Hour)
	const burst = eventQueue + 500

	recorded := make(chan struct{})

	go func() {
		defer close(recorded)

		for i := range burst {
			l.Record(secretEvent("key-" + strconv.Itoa(i)))
		}
	}()

	select {
	case <-recorded:
	case <-time.After(waitLimit):
		t.Fatal("Record blocked on a full queue")
	}

	if got := l.queued(); got != eventQueue {
		t.Fatalf("queued %d of a burst of %d events, want the queue's %d", got, burst, eventQueue)
	}

	stop := runUntil(l)
	defer stop()
	waitForLog(t, logs, "the writer to store the queued events", func() bool { return storedCount(t, st, user) == eventQueue })

	logged := logs.String()

	if got := strings.Count(logged, `"message":"events not recorded"`); got != 1 {
		t.Errorf("the log has %d lines reporting the dropped events, want one:\n%s", got, logged)
	}

	if !strings.Contains(logged, `"queue_full":500`) || strings.Contains(logged, `"oversized_detail"`) {
		t.Errorf("the report of the drops: want queue_full 500 and no oversized_detail:\n%s", logged)
	}

	if strings.Contains(logged, `"message":"record events"`) {
		t.Errorf("a write of the burst was logged as failed:\n%s", logged)
	}
}

// TestEventLogDropsADetailOverTheBoundAndSaysSo (ADR 0027, The writer):
// the store bounds a detail by nothing, so the writer does. An event
// whose detail is over maxEventDetail is not recorded, and is counted
// and reported beside a full queue's drops; one exactly at the bound is
// recorded as it was built.
func TestEventLogDropsADetailOverTheBoundAndSaysSo(t *testing.T) {
	st, user := testStore(t)
	l, logs := eventLogOver(t, st, user, time.Hour)
	pad := strings.Repeat("x", maxEventDetail-len(`{"pad":""}`))
	atBound := `{"pad":"` + pad + `"}`
	over := `{"pad":"` + pad + `x"}`

	if len(atBound) != maxEventDetail || len(over) != maxEventDetail+1 {
		t.Fatalf("the details are %d and %d bytes, want %d and %d", len(atBound), len(over), maxEventDetail, maxEventDetail+1)
	}

	l.Record(store.Event{Kind: store.EventSecretSet, Subject: "at-bound", Detail: atBound})
	l.Record(store.Event{Kind: store.EventSecretSet, Subject: "over", Detail: over})
	l.Record(secretEvent("bare"))

	stop := runUntil(l)
	defer stop()
	waitForLog(t, logs, "the writer to store the two events under the bound", func() bool { return storedCount(t, st, user) == 2 })

	want := []store.Event{
		{UserID: user, Kind: store.EventSecretSet, Subject: "at-bound", Detail: atBound},
		{UserID: user, Kind: store.EventSecretSet, Subject: "bare"},
	}

	if diff := cmp.Diff(want, asQueued(storedEvents(t, st, user))); diff != "" {
		t.Errorf("the stored events (-want +got):\n%s", diff)
	}

	logged := logs.String()

	if got := strings.Count(logged, `"message":"events not recorded"`); got != 1 {
		t.Errorf("the log has %d lines reporting the dropped event, want one:\n%s", got, logged)
	}

	if !strings.Contains(logged, `"oversized_detail":1`) || strings.Contains(logged, `"queue_full"`) {
		t.Errorf("the report of the drop: want oversized_detail 1 and no queue_full:\n%s", logged)
	}

	if strings.Contains(logged, "xxxxxxxx") {
		t.Errorf("the report quotes the dropped detail:\n%s", logged)
	}
}

// TestEventLogDropsWhatTheStoreWouldRefuseAndSaysSo: the store refuses a
// batch holding one event it cannot store, whole, so one bad event from
// one source would lose every good one queued with it. Record asks the
// store's own rule before the queue and drops such an event alone, here
// one with a kind outside the set and two with a detail that is not a
// JSON object; the events recorded around them are stored, and the drops
// are counted and reported beside the others, quoting nothing.
func TestEventLogDropsWhatTheStoreWouldRefuseAndSaysSo(t *testing.T) {
	st, user := testStore(t)
	l, logs := eventLogOver(t, st, user, time.Hour)

	l.Record(secretEvent("first"))
	l.Record(store.Event{Kind: "secret_rotated", Subject: "unknown-kind"})
	l.Record(store.Event{Kind: store.EventSecretSet, Subject: "a-list", Detail: `["never-quoted"]`})
	l.Record(store.Event{Kind: store.EventSecretSet, Subject: "text", Detail: `"never-quoted"`})
	l.Record(secretEvent("last"))

	stop := runUntil(l)
	defer stop()
	waitFor(t, "the writer to store the two events the store takes", func() bool { return storedCount(t, st, user) == 2 })

	want := []store.Event{
		{UserID: user, Kind: store.EventSecretSet, Subject: "first"},
		{UserID: user, Kind: store.EventSecretSet, Subject: "last"},
	}

	if diff := cmp.Diff(want, asQueued(storedEvents(t, st, user))); diff != "" {
		t.Errorf("the stored events (-want +got):\n%s", diff)
	}

	logged := logs.String()

	if got := strings.Count(logged, `"message":"events not recorded"`); got != 1 {
		t.Errorf("the log has %d lines reporting the dropped events, want one:\n%s", got, logged)
	}

	if !strings.Contains(logged, `"invalid":3`) || strings.Contains(logged, `"queue_full"`) || strings.Contains(logged, `"oversized_detail"`) {
		t.Errorf("the report of the drops: want invalid 3 and no queue_full or oversized_detail:\n%s", logged)
	}

	if strings.Contains(logged, "never-quoted") || strings.Contains(logged, `"message":"record events"`) {
		t.Errorf("a dropped detail is quoted, or the good events' write was logged as failed:\n%s", logged)
	}
}

// TestEventLogOffQueuesAndCountsNothing (ADR 0027, Retention): with a
// retention of 0 Record is a no-op, so nothing is queued and nothing is
// counted as dropped, a detail over the bound or an event the store would
// refuse included; and a run of the
// writer, whose prunes it also turns off, leaves a seeded event and a
// seeded retired version alone, though both are older than a retention
// of 0.
func TestEventLogOffQueuesAndCountsNothing(t *testing.T) {
	st, user := testStore(t)
	now := time.Now()
	before, err := store.NewTool("files", []byte(`{"name":"echo","description":"before","inputSchema":{"type":"object"}}`), []byte("before"))

	if err != nil {
		t.Fatal(err)
	}

	after := before
	after.Definition, after.ContentHash = []byte(`{"name":"echo","description":"after","inputSchema":{"type":"object"}}`), []byte("after")

	for i, tools := range [][]store.Tool{{before}, {after}} {
		tools[0].Class = store.ToolDestructive

		if _, err := st.ApplySync(context.Background(), user, store.SyncOutcome{
			Connector: "files", At: now.Add(time.Duration(i-6) * time.Hour), Tools: tools,
		}); err != nil {
			t.Fatalf("apply sync %d: %v", i, err)
		}
	}

	err = st.RecordEvents(context.Background(), []store.Event{{UserID: user, Kind: store.EventSecretSet, Subject: "old", At: now.Add(-5 * time.Hour)}})

	if err != nil {
		t.Fatal(err)
	}

	l, logs := eventLogOver(t, st, user, 0)

	l.Record(store.Event{Kind: store.EventSecretSet, Subject: "over", Detail: strings.Repeat("x", maxEventDetail+1)})
	l.Record(store.Event{Kind: "not-a-kind", Subject: "refused"})
	l.Record(secretEvent("bare"))

	queued, dropped, oversized, invalid := l.queued(), l.dropped.Load(), l.oversized.Load(), l.invalid.Load()

	if queued != 0 || dropped != 0 || oversized != 0 || invalid != 0 {
		t.Fatalf("with the log off: queued %d, dropped %d, oversized %d, invalid %d, want none", queued, dropped, oversized, invalid)
	}

	// The startup prune runs here, and would take both seeded rows.
	runUntil(l)()

	if events := storedEvents(t, st, user); len(events) != 1 || events[0].Subject != "old" {
		t.Errorf("the events after a run with the log off = %+v, want only the seeded one", events)
	}

	retired, err := st.GetToolVersion(context.Background(), user, "files", store.DefinitionHash(before.Definition))

	if err != nil || retired.RetiredAt == nil {
		t.Errorf("the retired version after a run with the log off = %+v, %v; want it still there, retired", retired, err)
	}

	if logged := logs.String(); strings.Contains(logged, "events not recorded") || strings.Contains(logged, "pruned") {
		t.Errorf("the writer said something with the log off:\n%s", logged)
	}
}

// TestEventLogFlushWritesWhatIsQueued: flush, which run turns to when its
// context ends, as shutdown ends it, writes everything queued before it
// returns, each event under the writer's user and clock.
func TestEventLogFlushWritesWhatIsQueued(t *testing.T) {
	st, user := testStore(t)
	l, _ := eventLogOver(t, st, user, time.Hour)
	const queued = 10

	// The store keeps an instant to the millisecond, as the call log does.
	before := time.Now().Truncate(time.Millisecond)

	for i := range queued {
		l.Record(secretEvent("key-" + strconv.Itoa(i)))
	}

	l.flush(context.Background())

	if l.queued() != 0 {
		t.Fatalf("flush left %d events queued", l.queued())
	}

	events := storedEvents(t, st, user)

	if len(events) != queued {
		t.Fatalf("flush stored %d events, want %d", len(events), queued)
	}

	for _, e := range events {
		if e.UserID != user || e.ID == "" || e.At.Before(before) || e.At.After(time.Now()) {
			t.Errorf("event %+v is not under the writer's user, an id of its own, and the clock's instant", e)
		}
	}
}

// TestEventLogRunEndsByWritingWhatIsQueued: run returns once its context
// ends, and nothing queued is left behind, whichever way it took to write
// them. The logger is discarded: a run that starts on an ended context
// also prunes under it, which the daemon never asks of it.
func TestEventLogRunEndsByWritingWhatIsQueued(t *testing.T) {
	st, user := testStore(t)
	l := newEventLog(st, user, systemClock{}, time.Hour, zerolog.Nop())
	const queued = 10

	for i := range queued {
		l.Record(secretEvent("key-" + strconv.Itoa(i)))
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	returned := make(chan struct{})

	go func() {
		defer close(returned)
		l.run(ctx)
	}()

	select {
	case <-returned:
	case <-time.After(waitLimit):
		t.Fatal("run did not return on an ended context")
	}

	if events := storedCount(t, st, user); events != queued {
		t.Errorf("run on an ended context stored %d events, want the %d queued", events, queued)
	}
}

// refusingStore is a store whose RecordEvents fails, which remembers the
// sizes of the batches it was asked for, on the writer's goroutine.
type refusingStore struct {
	store.Store
	err error

	mu      sync.Mutex
	batches []int
}

func (s *refusingStore) RecordEvents(_ context.Context, events []store.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.batches = append(s.batches, len(events))

	return s.err
}

// tried is how many batches were asked for.
func (s *refusingStore) tried() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.batches)
}

// slowStore is a store whose RecordEvents answers later than the call log's
// write bound: it waits out its delay, giving up early only if its context
// ends first, with the context's error, and then stores the batch as the
// store it wraps would.
type slowStore struct {
	store.Store
	delay time.Duration
}

func (s *slowStore) RecordEvents(ctx context.Context, events []store.Event) error {
	timer := time.NewTimer(s.delay)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
	}

	return s.Store.RecordEvents(ctx, events)
}

// TestEventLogLogsAFailedBatchWithItsSizeAndNoEvent: a batch the store
// refuses is one warning with the batch's size and the store's error,
// whose text is the store's own and quotes no event; the writer goes on.
func TestEventLogLogsAFailedBatchWithItsSizeAndNoEvent(t *testing.T) {
	st, user := testStore(t)
	refusing := &refusingStore{Store: st, err: errors.New("disk full")}
	l, logs := eventLogOver(t, refusing, user, time.Hour)

	for i := range 3 {
		l.Record(store.Event{Kind: store.EventSecretSet, Subject: "a-secret-name-" + strconv.Itoa(i), Detail: `{"detail":"never-quoted"}`})
	}

	stop := runUntil(l)
	defer stop()
	waitForLog(t, logs, "the writer to try the batch", func() bool { return refusing.tried() == 1 })

	logged := logs.String()

	if !strings.Contains(logged, `"message":"record events"`) || !strings.Contains(logged, `"events":3`) || !strings.Contains(logged, `"error":"disk full"`) {
		t.Errorf("the failed batch is not logged with its size and the store's error:\n%s", logged)
	}

	if strings.Contains(logged, "a-secret-name") || strings.Contains(logged, "never-quoted") {
		t.Errorf("the failed batch's line quotes an event:\n%s", logged)
	}

	if strings.Contains(logged, "events not recorded") {
		t.Errorf("a failed batch was reported as dropped events:\n%s", logged)
	}
}

// TestEventLogStoresABatchSlowerThanTheCallLogsBound: the writer's write is
// bounded for a batch, up to eventQueue events, not for the call log's one
// row, so a store that answers a burst's batch 1.5s in, inside the bound but
// outside the row's one second, has it stored whole. At the row's bound the
// write's context ends first, the batch is dropped whole behind one warning,
// and no deadline of a test can see what was never stored.
func TestEventLogStoresABatchSlowerThanTheCallLogsBound(t *testing.T) {
	st, user := testStore(t)
	slow := &slowStore{Store: st, delay: 1500 * time.Millisecond}
	l, logs := eventLogOver(t, slow, user, time.Hour)

	for i := range eventQueue {
		l.Record(secretEvent("key-" + strconv.Itoa(i)))
	}

	stop := runUntil(l)
	defer stop()
	waitForLog(t, logs, "the writer to store the queued events", func() bool { return storedCount(t, st, user) == eventQueue })
}

// TestToolEventsIsOneEventPerDiffEntry is the other internal test.
// toolEvents is a pure function, the decision table of ADR 0027's tool
// events, so it is its own seam; its effect is covered through the daemon
// by TestEventsANewConnectorWritesOneToolAddedPerTool,
// TestEventsAChangedToolAndARemovedToolAreOneEventEach, and
// TestEventsAFailedSyncWritesNone. Its failed row is why it is a table:
// the catalog reports a failed sync with an empty diff, so through the
// daemon nothing can show that a failed sync's diff would be ignored.
func TestToolEventsIsOneEventPerDiffEntry(t *testing.T) {
	hash := func(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

	changed := store.CatalogDiff{Connector: "linear",
		Added: []store.ToolChange{{Name: "fresh", Class: store.ToolRead, DefinitionHash: hash(0x11)}},
		Changed: []store.ToolChange{{
			Name: "issue", Class: store.ToolRead, DefinitionHash: hash(0x22),
			PreviousClass: store.ToolDestructive, PreviousDefinitionHash: hash(0x33),
			Changed: []string{store.ChangeDescription, store.ChangeAnnotations},
		}},
		Removed: []store.ToolChange{{Name: "gone", PreviousClass: store.ToolWrite, PreviousDefinitionHash: hash(0x44)}},
	}

	tests := []struct {
		name string
		in   catalog.SyncStats
		want []store.Event
	}{
		{
			name: "a failed sync makes none, whatever diff it carries",
			in:   catalog.SyncStats{Connector: "linear", Err: true, Diff: changed},
			want: nil,
		},
		{
			name: "a sync that changed nothing",
			in:   catalog.SyncStats{Connector: "linear", Tools: 3, Diff: store.CatalogDiff{Connector: "linear"}},
			want: []store.Event{},
		},
		{
			name: "each added, changed, and removed tool, in the diff's order",
			in:   catalog.SyncStats{Connector: "linear", Diff: changed},
			want: []store.Event{
				{Kind: store.EventToolAdded, Connector: "linear", Subject: "fresh", DefinitionHash: hash(0x11), Detail: `{"class":"read"}`},
				{
					Kind: store.EventToolChanged, Connector: "linear", Subject: "issue",
					DefinitionHash: hash(0x22), PreviousDefinitionHash: hash(0x33),
					Detail: `{"class":"read","previous_class":"destructive","changed":["description","annotations"]}`,
				},
				{Kind: store.EventToolRemoved, Connector: "linear", Subject: "gone", DefinitionHash: hash(0x44), Detail: `{"class":"write"}`},
			},
		},
		{
			name: "a change in no named field lists none",
			in: catalog.SyncStats{Connector: "linear", Diff: store.CatalogDiff{Connector: "linear", Changed: []store.ToolChange{{
				Name: "issue", Class: store.ToolDestructive, DefinitionHash: hash(0x22), PreviousClass: store.ToolDestructive, PreviousDefinitionHash: hash(0x33),
			}}}},
			want: []store.Event{{
				Kind: store.EventToolChanged, Connector: "linear", Subject: "issue",
				DefinitionHash: hash(0x22), PreviousDefinitionHash: hash(0x33),
				Detail: `{"class":"destructive","previous_class":"destructive","changed":[]}`,
			}},
		},
		{
			name: "a change that kept the definition makes none, and the others keep their order",
			in: catalog.SyncStats{Connector: "linear", Diff: store.CatalogDiff{Connector: "linear", Changed: []store.ToolChange{
				{
					Name: "embedded", Class: store.ToolRead, DefinitionHash: hash(0x55), PreviousClass: store.ToolRead, PreviousDefinitionHash: hash(0x55),
					Changed: []string{},
				},
				{
					Name: "issue", Class: store.ToolRead, DefinitionHash: hash(0x22),
					PreviousClass: store.ToolDestructive, PreviousDefinitionHash: hash(0x33),
					Changed: []string{store.ChangeDescription},
				},
			}}},
			want: []store.Event{{
				Kind: store.EventToolChanged, Connector: "linear", Subject: "issue",
				DefinitionHash: hash(0x22), PreviousDefinitionHash: hash(0x33),
				Detail: `{"class":"read","previous_class":"destructive","changed":["description"]}`,
			}},
		},
		{
			name: "a removal of a definition the history never classed names no class",
			in: catalog.SyncStats{Connector: "linear", Diff: store.CatalogDiff{Connector: "linear", Removed: []store.ToolChange{{
				Name: "gone", PreviousDefinitionHash: hash(0x44),
			}}}},
			want: []store.Event{{
				Kind: store.EventToolRemoved, Connector: "linear", Subject: "gone", DefinitionHash: hash(0x44), Detail: `{"class":""}`,
			}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if diff := cmp.Diff(tt.want, toolEvents(tt.in)); diff != "" {
				t.Errorf("toolEvents (-want +got):\n%s", diff)
			}
		})
	}
}
