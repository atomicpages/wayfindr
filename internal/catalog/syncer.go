// Package catalog keeps the catalog in step with the upstreams: the Syncer
// fetches a connector's tool list, turns it into catalog entries with their
// embed text and content hash, and reconciles them into the store (design
// §7.4).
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

// ToolLister lists the tools a connector serves. upstream.Manager satisfies
// it; catalog does not import upstream, as the two are siblings (design §2).
type ToolLister interface {
	ListTools(ctx context.Context, connector string) ([]*mcp.Tool, error)
}

// Options configures a Syncer.
type Options struct {
	Lister ToolLister
	Store  store.Store
	// UserID owns the catalog rows. Local mode has exactly one user.
	UserID string
	Logger zerolog.Logger
	// Now stamps sync records. Nil means time.Now.
	Now func() time.Time
}

// Syncer syncs connectors into the catalog. At most one sync runs per
// connector at a time; every request that arrives while one runs is
// coalesced into a single rerun, so a burst of triggers costs at most two
// tool listings.
type Syncer struct {
	lister ToolLister
	store  store.Store
	userID string
	log    zerolog.Logger
	now    func() time.Time

	wg      sync.WaitGroup
	mu      sync.Mutex
	flights map[string]*flight // connectors with a sync running
}

// flight is the sync loop of one connector: the run in progress and the
// rerun queued behind it, if any.
type flight struct {
	next *run
}

// run is one sync of a connector. done is closed when it finishes, after
// which err holds its outcome.
type run struct {
	done    chan struct{}
	err     error
	waiters int // Sync calls waiting on this run
}

// New returns a Syncer.
func New(opts Options) *Syncer {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &Syncer{
		lister:  opts.Lister,
		store:   opts.Store,
		userID:  opts.UserID,
		log:     opts.Logger,
		now:     now,
		flights: map[string]*flight{},
	}
}

// Sync syncs connector and waits for the outcome. If a sync of connector is
// already running, Sync waits for the rerun queued behind it, so the result
// always reflects the upstream as of some time after the call. ctx bounds
// only the wait: the sync itself runs to completion for the other callers
// coalesced into it, bounded by the lister's own timeout.
func (s *Syncer) Sync(ctx context.Context, connector string) error {
	r := s.enqueue(ctx, connector, true)
	select {
	case <-r.done:
		return r.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Request starts a sync of connector in the background and returns at once;
// a failure is logged. It is what upstream's OnToolsChanged hook calls. ctx
// supplies values only; the sync is not cancelled with it.
func (s *Syncer) Request(ctx context.Context, connector string) {
	s.enqueue(ctx, connector, false)
}

// Wait blocks until every sync started so far has finished. The daemon calls
// it at shutdown, after closing the upstreams and before closing the store.
func (s *Syncer) Wait() {
	s.wg.Wait()
}

// EmbedPending embeds catalog entries whose embedding is missing or was made
// by another model. It is a no-op until embeddings land (milestone M5); the
// entries stay lexically searchable meanwhile.
func (s *Syncer) EmbedPending(_ context.Context) error {
	return nil
}

// enqueue returns the run that will satisfy a request made now: a new run if
// connector is idle, otherwise the rerun queued behind the running sync.
func (s *Syncer) enqueue(ctx context.Context, connector string, wait bool) *run {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f, ok := s.flights[connector]; ok {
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
	s.flights[connector] = f
	ctx = context.WithoutCancel(ctx)
	s.wg.Go(func() { s.loop(ctx, connector, f, r) })
	return r
}

func newRun() *run { return &run{done: make(chan struct{})} }

// loop runs r, then each rerun queued while the previous run was in
// progress, until none is queued.
func (s *Syncer) loop(ctx context.Context, connector string, f *flight, r *run) {
	for {
		err := s.syncOnce(ctx, connector)
		s.mu.Lock()
		waiters := r.waiters
		s.mu.Unlock()
		if err != nil && waiters == 0 {
			s.log.Error().Err(err).Str("connector", connector).Msg("catalog sync failed")
		}
		r.err = err
		close(r.done)

		s.mu.Lock()
		if f.next == nil {
			delete(s.flights, connector)
			s.mu.Unlock()
			return
		}
		r, f.next = f.next, nil
		s.mu.Unlock()
	}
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
	return s.EmbedPending(ctx)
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
