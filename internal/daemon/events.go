package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/catalog"
	"github.com/atomicpages/wayfindr/internal/store"
)

const (
	// eventQueue is how many events may wait for the writer. Beyond it, an
	// event is dropped rather than slowing the sync that made it. One sync
	// of a large connector is a burst, so it is four callQueue's 256
	// (ADR 0027).
	eventQueue = 1024
	// maxEventDetail bounds an event's detail. Every detail is built in
	// this package from names, hashes, classes, and short lists, so no
	// kind needs more, and the store bounds the column by nothing: an
	// event over the bound is dropped rather than stored.
	maxEventDetail = 4 << 10

	// The event writer's write is bounded for a batch, not a row as the
	// call log's is: one write carries up to eventQueue events, and a
	// batch of 1024 took 14 ms to store without the race detector and
	// 420 ms with it, on a fast machine, so the call log's one second
	// cancels a burst's insert on a shared runner under the detector and
	// the batch is lost whole behind one warning. A stuck store holds the
	// writer for this long while the queue fills and drops.
	eventWriteTimeout = 10 * time.Second

	// The flush at shutdown and the prune are the call log's.
	eventFlushTimeout = callFlushTimeout
	eventPruneTimeout = callPruneTimeout
)

// eventLog is the event log (GLOSSARY: Event log; ADR 0027). Whatever
// changed hands it each event through Record, which never blocks: the
// syncs their tool events (toolEvents), and the other sources theirs,
// connector, token, secret, credential, and approval, each from its own
// file. One writer stores the events in batches and, every pruneEvery,
// deletes those older than the retention, then the tool versions retired
// longer than it that nothing retained names. A retention of 0 turns the
// log off: nothing is recorded and nothing is pruned. It is the call
// log's writer with another row and a deeper queue.
type eventLog struct {
	store  store.Store
	userID string
	clock  Clock
	log    zerolog.Logger

	// retention is events.retention in nanoseconds; a reload sets it, and
	// Record and each prune read it, so a shorter one takes effect from
	// the next event and at the next prune, and 0 turns the log off.
	retention atomic.Int64
	queue     chan store.Event
	// dropped counts the events a full queue turned away, oversized
	// those turned away for a detail over maxEventDetail, and invalid
	// those turned away because the store would refuse them, each since
	// the writer last reported them.
	dropped   atomic.Int64
	oversized atomic.Int64
	invalid   atomic.Int64
}

func newEventLog(st store.Store, userID string, clock Clock, retention time.Duration, log zerolog.Logger) *eventLog {
	l := &eventLog{store: st, userID: userID, clock: clock, log: log, queue: make(chan store.Event, eventQueue)}
	l.retention.Store(int64(retention))

	return l
}

// Record queues e for the writer and returns at once: it never waits on
// the store. The caller says what changed (ADR 0027): Kind, Connector,
// Subject, a tool event's two definition hashes, and Detail, a JSON
// object of at most maxEventDetail that holds names, ids, hashes,
// classes, and counts, and never a secret value, a token value, or an
// argument. UserID and At are set here, from the daemon's user and clock,
// and ID is the store's. While the log is off nothing is queued. An event
// whose detail is over the bound, that the store would refuse, or that
// finds the queue full, is dropped rather than recorded: the writer counts
// the drops and reports them in its log, since Record has no way to return
// one without slowing the code that made the event.
func (l *eventLog) Record(e store.Event) {
	if l.Retention() <= 0 {
		return
	}

	if len(e.Detail) > maxEventDetail {
		l.oversized.Add(1)

		return
	}

	// The store refuses a batch holding one event it cannot store, whole,
	// so one source's mistake would lose every event queued with it. The
	// store's own rule decides here, before the queue, so the two cannot
	// part: a kind outside the set or a detail that is not a JSON object
	// is a bug in the source that built it, and is never stored.
	if store.CheckEvents([]store.Event{e}) != nil {
		l.invalid.Add(1)

		return
	}

	e.UserID, e.At = l.userID, l.clock.Now()

	select {
	case l.queue <- e:
	default:
		l.dropped.Add(1)
	}
}

// queued is how many events wait for the writer.
func (l *eventLog) queued() int { return len(l.queue) }

// Retention is the current events.retention; 0 while the log is off.
func (l *eventLog) Retention() time.Duration { return time.Duration(l.retention.Load()) }

// setRetention applies events.retention, as on a reload: Record reads it
// on every event, and each prune reads it, so a shorter one takes effect
// at the next prune.
func (l *eventLog) setRetention(retention time.Duration) {
	l.retention.Store(int64(retention))
}

// run writes the queued events and prunes, once at the start and then
// every pruneEvery, until ctx ends. It then writes what is still queued,
// within eventFlushTimeout, and returns.
func (l *eventLog) run(ctx context.Context) {
	l.prune(ctx)
	// One timer across writes: a steady stream of events must not keep
	// putting the prune off.
	timer := l.clock.NewTimer(pruneEvery)

	for {
		select {
		case e := <-l.queue:
			// Not ctx: when shutdown begins with events queued, select may
			// still pick this case, and they must be stored like the ones
			// flush writes. eventWriteTimeout bounds the write.
			l.write(context.WithoutCancel(ctx), e)
		case <-timer.C():
			l.prune(ctx)
			timer = l.clock.NewTimer(pruneEvery)
		case <-ctx.Done():
			timer.Stop()
			l.flush(context.WithoutCancel(ctx))

			return
		}
	}
}

// flush writes the queued events until the queue is empty or
// eventFlushTimeout has passed; the rest are dropped.
func (l *eventLog) flush(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, eventFlushTimeout)
	defer cancel()

	for {
		select {
		case e := <-l.queue:
			if ctx.Err() != nil {
				l.dropped.Add(1)

				continue
			}

			l.write(ctx, e)
		default:
			l.reportDropped()

			return
		}
	}
}

// write stores first together with everything queued behind it, in one
// call: a sync's events arrive as a burst, and one write is one
// transaction, whole or not at all.
func (l *eventLog) write(ctx context.Context, first store.Event) {
	l.reportDropped()

	batch := []store.Event{first}

drain:
	for {
		select {
		case e := <-l.queue:
			batch = append(batch, e)
		default:
			break drain
		}
	}

	ctx, cancel := context.WithTimeout(ctx, eventWriteTimeout)
	defer cancel()

	if err := l.store.RecordEvents(ctx, batch); err != nil {
		// The error's text is the store's, which quotes no event content
		// this package did not build itself, and names no tool.
		l.log.Warn().Err(err).Int("events", len(batch)).Msg("record events")
	}
}

// reportDropped logs the events dropped since the last report, if any, so
// a burst of drops is one log line that says how many were dropped for
// each reason.
func (l *eventLog) reportDropped() {
	full, oversized, invalid := l.dropped.Swap(0), l.oversized.Swap(0), l.invalid.Swap(0)

	if full == 0 && oversized == 0 && invalid == 0 {
		return
	}

	e := l.log.Warn()

	if full > 0 {
		e = e.Int64("queue_full", full)
	}

	if oversized > 0 {
		e = e.Int64("oversized_detail", oversized)
	}

	if invalid > 0 {
		e = e.Int64("invalid", invalid)
	}

	e.Msg("events not recorded")
}

// prune runs at the start and then every pruneEvery, and only while the
// log is on: with it off nothing is pruned, whatever a retention of 0
// would take. First the events older than the retention go, then the
// versions retired for longer than it that nothing retained names, since
// an event deleted a moment ago no longer keeps one (ADR 0027). Each has
// its own bounded context, and each goes on whether the other failed.
// The drops are reported here too: a full queue's are reported by the
// write that follows them, but a detail over the bound may be the last
// thing recorded for hours.
func (l *eventLog) prune(ctx context.Context) {
	l.reportDropped()

	retention := l.Retention()

	if retention <= 0 {
		return
	}

	before := l.clock.Now().Add(-retention)
	l.pruneEvents(ctx, before)
	l.pruneVersions(ctx, before)
}

// pruneEvents deletes the events that happened before before. A prune
// that changed nothing is not logged.
func (l *eventLog) pruneEvents(ctx context.Context, before time.Time) {
	ctx, cancel := context.WithTimeout(ctx, eventPruneTimeout)
	defer cancel()

	n, err := l.store.PruneEvents(ctx, l.userID, before)

	if err != nil {
		l.log.Warn().Err(err).Msg("prune event log")

		return
	}

	if n > 0 {
		l.log.Debug().Int64("events", n).Msg("pruned event log")
	}
}

// pruneVersions deletes the tool versions retired before before that no
// retained call or event names: the store decides what references one. A
// current version is never a candidate.
func (l *eventLog) pruneVersions(ctx context.Context, before time.Time) {
	ctx, cancel := context.WithTimeout(ctx, eventPruneTimeout)
	defer cancel()

	n, err := l.store.PruneToolVersions(ctx, l.userID, before)

	if err != nil {
		l.log.Warn().Err(err).Msg("prune tool versions")

		return
	}

	if n > 0 {
		l.log.Debug().Int64("versions", n).Msg("pruned tool versions")
	}
}

// keepEvents runs the event log's writer until ctx ends or stop is called;
// stop waits for it to write what is queued.
func (d *Daemon) keepEvents(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})

	go func() {
		defer close(done)
		d.events.run(ctx)
	}()

	return func() {
		cancel()
		<-done
	}
}

// toolEvents is the tool events of one finished sync (ADR 0027): none
// when it failed, since a failed listing commits nothing and a sync that
// never reached the store has no diff to describe; otherwise one per
// entry of the diff the store committed whose definition changed, in the
// diff's order, each tool by name: those it added, then changed, then
// removed. An entry whose two hashes are equal, a sync that rebuilt a
// tool's embedding and stored the same definition, makes none: it is no
// change to what an agent is shown. The names are the
// store's, as the upstream published them, and unclipped, since the store
// requires only that a name be non-empty; the hashes are the store's too.
// Both go into the event as they are; the log never carries them. The
// readers make the names printable where they show them: `wayfindr
// events` through redact.Visible, and the console's Events page the same
// way. At and UserID are left for the writer.
//
// The other sources, connector, token, secret, credential, and approval,
// build their events the same way, each in its own file, and hand them to
// the same Record.
func toolEvents(s catalog.SyncStats) []store.Event {
	if s.Err {
		return nil
	}

	diff := s.Diff
	events := make([]store.Event, 0, len(diff.Added)+len(diff.Changed)+len(diff.Removed))

	for _, c := range diff.Added {
		events = append(events, store.Event{
			Kind: store.EventToolAdded, Connector: diff.Connector, Subject: c.Name,
			DefinitionHash: c.DefinitionHash,
			Detail:         eventDetail(classDetail{Class: string(c.Class)}),
		})
	}

	for _, c := range diff.Changed {
		if bytes.Equal(c.PreviousDefinitionHash, c.DefinitionHash) {
			// The sync rewrote the tool's row for a new embedding and
			// stored the same definition: no version moved, and nothing
			// changed for an agent.
			continue
		}

		changed := slices.Clone(c.Changed)

		if changed == nil {
			// The bytes differ in none of the named fields: an empty list
			// says so, where none would read as a missing one.
			changed = []string{}
		}

		events = append(events, store.Event{
			Kind: store.EventToolChanged, Connector: diff.Connector, Subject: c.Name,
			DefinitionHash:         c.DefinitionHash,
			PreviousDefinitionHash: c.PreviousDefinitionHash,
			Detail: eventDetail(changeDetail{
				Class: string(c.Class), PreviousClass: string(c.PreviousClass), Changed: changed,
			}),
		})
	}

	for _, c := range diff.Removed {
		// A removal names the definition it lost, and the class that
		// definition had.
		events = append(events, store.Event{
			Kind: store.EventToolRemoved, Connector: diff.Connector, Subject: c.Name,
			DefinitionHash: c.PreviousDefinitionHash,
			Detail:         eventDetail(classDetail{Class: string(c.PreviousClass)}),
		})
	}

	return events
}

// classDetail is the detail of a tool's addition or removal: the class of
// the definition the event names.
type classDetail struct {
	Class string `json:"class"`
}

// changeDetail is the detail of a tool's change: the new definition's
// class, the one it replaced, and the fields that differed, the
// store.Change constants in the diff's order. The two hashes are the
// event's own columns, not repeated here.
type changeDetail struct {
	Class         string   `json:"class"`
	PreviousClass string   `json:"previous_class"`
	Changed       []string `json:"changed"`
}

// eventDetail is d as the JSON text an event stores. Every source builds
// its detail through it, from names, kinds, classes, short lists, and
// times, and never a value.
func eventDetail(d any) string {
	b, _ := json.Marshal(d) // strings, a short list of them, and a time: never fails

	return string(b)
}
