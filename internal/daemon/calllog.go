package daemon

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/store"
)

const (
	// callQueue is how many calls may wait for the writer. Beyond it, a
	// call is dropped rather than slowing the call_tool that made it.
	callQueue = 256
	// callWriteTimeout bounds one call-log write, so a stuck store holds
	// up the queue for at most this long per call.
	callWriteTimeout = time.Second
	// callFlushTimeout bounds writing the queued calls at shutdown.
	callFlushTimeout = 2 * time.Second
	// callPruneTimeout bounds one prune, of payloads or of rows. The
	// writer waits for it, so a prune held up by a lock or a large first
	// delete must not stall the queue for long; one that times out
	// changes nothing, and the next prune tries again.
	callPruneTimeout = 10 * time.Second
	// pruneEvery is how often the prunes run after the one at start.
	pruneEvery = time.Hour
)

// callLog is the call log (GLOSSARY: Call log). The gateway hands it every
// call_tool call through Record, which never blocks; one writer stores the
// calls and, every pruneEvery, clears the payloads of those older than the
// capture retention, then deletes those older than the retention. A
// retention of 0 turns the log off: nothing is recorded, and no row is
// pruned. The payloads still expire (ADR 0026).
type callLog struct {
	store  store.Store
	userID string
	clock  Clock
	log    zerolog.Logger

	// retention is calls.retention in nanoseconds; a reload sets it.
	retention atomic.Int64
	// captureRetention is calls.capture_retention in nanoseconds: how
	// long a captured call's sealed payloads stay after the call started
	// (ADR 0026). A reload sets it, and each prune reads it, so a shorter
	// one takes effect at the next prune.
	captureRetention atomic.Int64
	queue            chan store.Call
	// dropped counts the calls dropped on a full queue since the writer
	// last reported them.
	dropped atomic.Int64

	// onDrop is told of each call dropped, and onWrite of each store write
	// (its time, and whether it failed): the operator metrics' hooks. They
	// never block, and are never nil.
	onDrop  func()
	onWrite func(d time.Duration, failed bool)
}

func newCallLog(st store.Store, userID string, clock Clock, retention, captureRetention time.Duration, log zerolog.Logger) *callLog {
	l := &callLog{store: st, userID: userID, clock: clock, log: log, queue: make(chan store.Call, callQueue),
		onDrop: func() {}, onWrite: func(time.Duration, bool) {}}
	l.setRetention(retention, captureRetention)

	return l
}

// Record implements gateway.Calls.
func (l *callLog) Record(c store.Call) {
	if l.Retention() <= 0 {
		return
	}

	select {
	case l.queue <- c:
	default:
		l.drop()
	}
}

// drop counts one call dropped: for the log line the writer reports, and
// for the metrics now, so a writer that is stuck is not why a drop shows
// late.
func (l *callLog) drop() {
	l.dropped.Add(1)
	l.onDrop()
}

// queued is how many calls wait for the writer.
func (l *callLog) queued() int { return len(l.queue) }

// Retention is the current calls.retention.
func (l *callLog) Retention() time.Duration { return time.Duration(l.retention.Load()) }

// setRetention applies the [calls] table's two retentions, as on a reload:
// how long a row stays, and how long a captured call's payloads do (ADR
// 0026). A shorter one takes effect for pruning at the next prune.
func (l *callLog) setRetention(retention, captureRetention time.Duration) {
	l.retention.Store(int64(retention))
	l.captureRetention.Store(int64(captureRetention))
}

// run writes the queued calls and prunes, once at the start and then
// every pruneEvery, until ctx ends. It then writes what is still queued,
// within callFlushTimeout, and returns.
func (l *callLog) run(ctx context.Context) {
	l.prune(ctx)
	// One timer across writes: a steady stream of calls must not keep
	// putting the prune off.
	timer := l.clock.NewTimer(pruneEvery)

	for {
		select {
		case c := <-l.queue:
			// Not ctx: when shutdown begins with calls queued, select may
			// still pick this case, and that call must be stored like the
			// ones flush writes. callWriteTimeout bounds the write.
			l.write(context.WithoutCancel(ctx), c)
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

// flush writes the queued calls until the queue is empty or
// callFlushTimeout has passed; the rest are dropped.
func (l *callLog) flush(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, callFlushTimeout)
	defer cancel()

	for {
		select {
		case c := <-l.queue:
			if ctx.Err() != nil {
				l.drop()

				continue
			}

			l.write(ctx, c)
		default:
			l.reportDropped()

			return
		}
	}
}

func (l *callLog) write(ctx context.Context, c store.Call) {
	l.reportDropped()
	ctx, cancel := context.WithTimeout(ctx, callWriteTimeout)
	defer cancel()

	start := time.Now()
	err := l.store.RecordCall(ctx, c)
	l.onWrite(time.Since(start), err != nil)

	if err != nil {
		l.log.Warn().Err(err).Str("connector", c.Connector).Str("tool", c.Tool).Msg("record call")
	}
}

// reportDropped logs the calls dropped since the last report, if any, so
// a burst of drops is one log line.
func (l *callLog) reportDropped() {
	if n := l.dropped.Swap(0); n > 0 {
		l.log.Warn().Int64("dropped", n).Msg("call log full; calls not recorded")
	}
}

// prune runs at the start and then every pruneEvery: first the payloads
// of the calls older than the capture retention are cleared, then the
// calls older than the retention are deleted, which takes their payloads
// with them (ADR 0026). Each has its own bounded context, and each goes on
// whether the other failed.
func (l *callLog) prune(ctx context.Context) {
	l.prunePayloads(ctx)
	l.pruneRows(ctx)
}

// prunePayloads clears the sealed payloads of the calls that started before
// the capture retention. It runs whatever the settings are: rows logged
// while capture was on may still hold payloads, so they age out with
// capture off, and with the log off, when no row is deleted (ADR 0026).
// The rows stay, keeping captured and their cut flags, so each still says
// it was captured, since expired. A prune that changed nothing is not
// logged.
func (l *callLog) prunePayloads(ctx context.Context) {
	retention := time.Duration(l.captureRetention.Load())

	ctx, cancel := context.WithTimeout(ctx, callPruneTimeout)
	defer cancel()

	n, err := l.store.PruneCallPayloads(ctx, l.userID, l.clock.Now().Add(-retention))

	if err != nil {
		l.log.Warn().Err(err).Msg("prune call payloads")

		return
	}

	if n > 0 {
		l.log.Debug().Int64("calls", n).Msg("pruned call payloads")
	}
}

// pruneRows deletes the calls that started before the retention. Only a
// positive retention deletes: 0 turns the log off, and nothing is pruned.
func (l *callLog) pruneRows(ctx context.Context) {
	retention := l.Retention()

	if retention <= 0 {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, callPruneTimeout)
	defer cancel()

	n, err := l.store.PruneCalls(ctx, l.userID, l.clock.Now().Add(-retention))

	if err != nil {
		l.log.Warn().Err(err).Msg("prune call log")

		return
	}

	if n > 0 {
		l.log.Debug().Int64("calls", n).Msg("pruned call log")
	}
}

// keepCallLog runs the call log's writer until ctx ends or stop is called;
// stop waits for it to write what is queued.
func (d *Daemon) keepCallLog(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})

	go func() {
		defer close(done)
		d.calls.run(ctx)
	}()

	return func() {
		cancel()
		<-done
	}
}
