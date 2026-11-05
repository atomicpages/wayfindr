// Package catalog keeps the catalog in step with the upstreams: the Syncer
// fetches a connector's tool list, turns it into catalog entries with their
// embed text and content hash, and reconciles them into the store; its
// embedding pass then embeds the pending entries (design §7.4).
//
// Shutdown order: close the upstream.Manager first, so no OnToolsChanged hook
// can Request a sync, then Syncer.Close(ctx), which refuses new work, stops
// the embedding pass, and waits for the running syncs, and only then the
// store they write to.
package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/store"
)

// ErrClosed is returned by Sync and EmbedPending once Close has begun.
var ErrClosed = errors.New("catalog syncer closed")

// ToolLister lists the tools a connector serves. upstream.Manager satisfies
// it; catalog does not import upstream, as the two are siblings (design §2).
type ToolLister interface {
	ListTools(ctx context.Context, connector string) ([]*mcp.Tool, error)
}

// Embedder embeds texts with one model. *embed.Client satisfies it.
type Embedder interface {
	// Embed returns one vector per input, in input order.
	Embed(ctx context.Context, inputs []string) ([][]float32, error)
	// ModelID is the model identity stored with each vector; an entry
	// embedded under another identity is pending.
	ModelID() string
}

// Options configures a Syncer.
type Options struct {
	Lister ToolLister
	Store  store.Store
	// Embedder embeds the catalog. Nil means no embedding provider is
	// configured: entries stay pending and search is lexical only.
	Embedder Embedder
	// UserID owns the catalog rows. Local mode has exactly one user.
	UserID string
	Logger zerolog.Logger
	// Now stamps sync records. Nil means time.Now.
	Now func() time.Time
}

// Syncer syncs connectors into the catalog and embeds the pending entries.
// At most one sync runs per connector at a time, and at most one embedding
// pass at all; every request that arrives while one runs is coalesced into a
// single rerun, so a burst of triggers costs at most two runs.
type Syncer struct {
	lister ToolLister
	store  store.Store
	userID string
	log    zerolog.Logger
	now    func() time.Time

	wg       sync.WaitGroup
	mu       sync.Mutex
	embedder Embedder        // nil: no embedding provider
	flights  map[job]*flight // jobs with a run in progress
	closed   bool            // Close has begun; no run may start
	closing  chan struct{}   // closed when Close begins; stops the embedding pass
	// drained is closed once every run has finished after Close began.
	drained   chan struct{}
	drainOnce sync.Once
}

// job is what a flight runs: the sync of one connector, or the embedding
// pass.
type job struct {
	embed     bool   // the embedding pass; connector is empty
	connector string // the connector to sync
}

// flight is the run loop of one job: the run in progress and the rerun
// queued behind it, if any.
type flight struct {
	next *run
}

// run is one run of a job. done is closed when it finishes, after which err
// holds its outcome.
type run struct {
	done    chan struct{}
	err     error
	waiters int // Sync or EmbedPending calls waiting on this run
}

// New returns a Syncer.
func New(opts Options) *Syncer {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &Syncer{
		lister:   opts.Lister,
		store:    opts.Store,
		embedder: opts.Embedder,
		userID:   opts.UserID,
		log:      opts.Logger,
		now:      now,
		flights:  map[job]*flight{},
		closing:  make(chan struct{}),
		drained:  make(chan struct{}),
	}
}

// Sync syncs connector and waits for the outcome. If a sync of connector is
// already running, Sync waits for the rerun queued behind it, so the result
// always reflects the upstream as of some time after the call. ctx bounds
// only the wait: the sync itself runs to completion for the other callers
// coalesced into it, bounded by the lister's own timeout. Once Close has
// begun, Sync returns ErrClosed.
//
// A successful sync requests an embedding pass but does not wait for it, so
// its outcome never depends on the embedding provider.
func (s *Syncer) Sync(ctx context.Context, connector string) error {
	return s.wait(ctx, s.enqueue(ctx, job{connector: connector}, true))
}

// Request starts a sync of connector in the background and returns at once;
// a failure is logged. It is what upstream's OnToolsChanged hook calls. ctx
// supplies values only; the sync is not cancelled with it. Once Close has
// begun, Request does nothing.
func (s *Syncer) Request(ctx context.Context, connector string) {
	if s.enqueue(ctx, job{connector: connector}, false) == nil {
		s.log.Debug().Str("connector", connector).Msg("catalog sync request after close ignored")
	}
}

// Close stops the Syncer: from the moment it is called no sync or embedding
// pass starts, a rerun queued behind a running one is dropped, its callers
// getting ErrClosed, and a running embedding pass is cancelled. It then waits
// for the running syncs to finish, or returns ctx.Err() if ctx ends first;
// the syncs carry on regardless, so a later Close can wait for them again.
// Close is idempotent.
func (s *Syncer) Close(ctx context.Context) error {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		close(s.closing)
	}
	s.mu.Unlock()
	// No wg.Go can follow: enqueue checks closed under mu before calling it.
	s.drainOnce.Do(func() {
		go func() {
			s.wg.Wait()
			close(s.drained)
		}()
	})
	select {
	case <-s.drained:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// wait waits for r and returns its outcome, or ctx.Err() if ctx ends first.
// A nil r means the request was refused because Close has begun.
func (s *Syncer) wait(ctx context.Context, r *run) error {
	if r == nil {
		return ErrClosed
	}
	select {
	case <-r.done:
		return r.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// enqueue returns the run of j that will satisfy a request made now: a new
// run if j is idle, otherwise the rerun queued behind the running one. It
// returns nil once Close has begun.
func (s *Syncer) enqueue(ctx context.Context, j job, wait bool) *run {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	if f, ok := s.flights[j]; ok {
		if f.next == nil {
			f.next = newRun()
		}
		if wait {
			f.next.waiters++
		}
		return f.next
	}
	r := newRun()
	if wait {
		r.waiters++
	}
	f := &flight{}
	s.flights[j] = f
	ctx = context.WithoutCancel(ctx)
	s.wg.Go(func() { s.loop(ctx, j, f, r) })
	return r
}

func newRun() *run { return &run{done: make(chan struct{})} }

// loop runs r, then each rerun queued while the previous run was in
// progress, until none is queued or Close has begun. A failure nobody waits
// for is logged.
func (s *Syncer) loop(ctx context.Context, j job, f *flight, r *run) {
	for {
		var err error
		if j.embed {
			err = s.embedOnce(ctx)
		} else {
			err = s.syncOnce(ctx, j.connector)
		}
		s.mu.Lock()
		waiters := r.waiters
		s.mu.Unlock()
		if err != nil && waiters == 0 {
			s.logFailure(j, err)
		}
		r.err = err
		close(r.done)

		s.mu.Lock()
		next := f.next
		f.next = nil
		if next == nil || s.closed {
			delete(s.flights, j)
			s.mu.Unlock()
			if next != nil {
				s.logJob(s.log.Debug(), j).Msg("catalog rerun dropped at close")
				next.err = ErrClosed
				close(next.done)
			}
			return
		}
		r = next
		s.mu.Unlock()
	}
}

// logFailure logs a failed run of j that nobody waits for.
func (s *Syncer) logFailure(j job, err error) {
	switch {
	case errors.Is(err, ErrClosed):
		s.logJob(s.log.Debug(), j).Msg("catalog run stopped at close")
	case j.embed:
		s.log.Error().Err(err).Msg("catalog embedding pass failed")
	default:
		s.log.Error().Err(err).Str("connector", j.connector).Msg("catalog sync failed")
	}
}

// logJob adds what identifies j to e.
func (s *Syncer) logJob(e *zerolog.Event, j job) *zerolog.Event {
	if j.embed {
		return e.Bool("embedding_pass", true)
	}
	return e.Str("connector", j.connector)
}

// syncOnce lists connector's tools, replaces its catalog with them, and
// records the outcome.
func (s *Syncer) syncOnce(ctx context.Context, connector string) error {
	start := s.now()
	tools, err := s.fetch(ctx, connector)
	if err == nil {
		var changed []string
		changed, err = s.store.ReplaceTools(ctx, s.userID, connector, tools)
		if err == nil {
			s.log.Debug().Str("connector", connector).Int("tools", len(tools)).
				Int("changed", len(changed)).Int64("duration_ms", s.now().Sub(start).Milliseconds()).
				Msg("catalog synced")
		}
	}
	if rerr := s.store.RecordSync(ctx, s.userID, connector, s.now(), err); rerr != nil {
		err = errors.Join(err, rerr)
	}
	if err != nil {
		return fmt.Errorf("sync %s: %w", connector, err)
	}
	s.RequestEmbed(ctx)
	return nil
}

// fetch lists connector's tools as catalog entries.
func (s *Syncer) fetch(ctx context.Context, connector string) ([]store.Tool, error) {
	listed, err := s.lister.ListTools(ctx, connector)
	if err != nil {
		return nil, err
	}
	tools := make([]store.Tool, 0, len(listed))
	for _, lt := range listed {
		if lt == nil {
			continue
		}
		def, err := json.Marshal(lt)
		if err != nil {
			return nil, fmt.Errorf("encode tool %s: %w", lt.Name, err)
		}
		t, err := store.NewTool(connector, def, nil)
		if err != nil {
			return nil, fmt.Errorf("tool %s: %w", lt.Name, err)
		}
		t.ContentHash = contentHash(t)
		tools = append(tools, t)
	}
	return tools, nil
}
