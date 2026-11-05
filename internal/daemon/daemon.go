// Package daemon wires Wayfindr's packages into the running daemon and owns
// its lifecycle: startup, the reload of a new config, and shutdown (design
// §7.8). Events travel upward through the callbacks it wires; nothing below
// it imports it.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/auth"
	"github.com/atomicpages/wayfindr/internal/catalog"
	"github.com/atomicpages/wayfindr/internal/clienttoken"
	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/embed"
	"github.com/atomicpages/wayfindr/internal/gateway"
	"github.com/atomicpages/wayfindr/internal/httpd"
	"github.com/atomicpages/wayfindr/internal/paths"
	"github.com/atomicpages/wayfindr/internal/resolve"
	"github.com/atomicpages/wayfindr/internal/secrets"
	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/store/drivers"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

const (
	// drainTimeout bounds how long shutdown waits for in-flight requests
	// (design §7.8).
	drainTimeout = 10 * time.Second
	// stopGrace is how long shutdown waits, once the drain has timed out
	// and the remaining requests were cancelled, for them to return.
	stopGrace = time.Second
	// syncerCloseTimeout is how long shutdown waits for the cancelled
	// catalog syncs before it warns and waits on. The upstreams are closed
	// by then, so syncs fail fast.
	syncerCloseTimeout = 10 * time.Second
)

// Options is what the daemon reads from the host. Tests substitute fakes.
type Options struct {
	// Env is the process environment and home directory: where the config
	// and data directory are, and the master key and client token
	// variables.
	Env paths.Env
	// LookupEnv resolves ${env:…} references, with os.LookupEnv semantics.
	// Nil means os.LookupEnv.
	LookupEnv func(key string) (string, bool)
	// Keychain is the OS keychain the master key may be in. Nil means none
	// is available.
	Keychain secrets.Keychain
	Logger   zerolog.Logger
	// Version is reported by /healthz and sent to clients and upstreams.
	Version string
	// Clock times the poll of HTTP connectors. Nil means the system clock.
	Clock Clock
	// Jitter draws from [0, 1) to spread each poll within its interval
	// (pollInterval). Nil means math/rand/v2.Float64.
	Jitter func() float64
}

// Daemon is a started daemon: its listener is bound and its store open.
// Serve runs it and, when its context ends, shuts it down. Every Daemon
// that New returns must be served, or its resources are never released.
type Daemon struct {
	log      zerolog.Logger
	paths    paths.Paths
	loadOpts config.Options
	initial  *config.Config

	store    store.Store
	userID   string
	manager  *upstream.Manager
	syncer   *catalog.Syncer
	gateway  *gateway.Gateway
	server   *httpd.Server
	resolver config.Resolver
	poller   *poller
	// cfgState is what the admin status reports of the config.
	cfgState *configState

	// stop is called when the drain times out; it cancels the requests
	// still running, such as long-lived streams and secret sets whose
	// retry is connecting, and the background work.
	stop context.CancelFunc
	// background runs the reconnects credential changes start; shutdown
	// waits for them once stop has cancelled them.
	background *background
	// onCredentialChanged is the broker's OnCredentialChanged hook.
	onCredentialChanged func(connector string)
	// broker cancels the auth flows of the connectors a reload removes or
	// moves to another url.
	broker *auth.Broker

	// mu serializes Reload with itself and with shutdown, and guards cfg
	// and closed.
	mu sync.Mutex
	// cfg is the one current config (design §7.8). It is nil until Serve's
	// initial apply.
	cfg    *config.Config
	closed bool
}

// Run starts the daemon and serves until ctx ends or the process gets
// SIGINT or SIGTERM, then shuts it down. It is `wayfindr serve`.
func Run(ctx context.Context, opts Options) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	d, err := New(ctx, opts)
	if err != nil {
		return err
	}
	return d.Serve(ctx)
}

// New performs startup up to serving (design §7.8 step 1): it loads the
// config, binds the listener, opens the store, ensures the local user,
// loads the master key, reads the client token, and builds the broker,
// manager, syncer, and gateway. It binds before opening the store, so a
// second daemon fails with "daemon already running?" before it touches
// the store a running daemon writes (design §9). On failure it releases
// whatever it had opened.
func New(ctx context.Context, opts Options) (d *Daemon, err error) {
	log := opts.Logger
	p, err := paths.Resolve(opts.Env)
	if err != nil {
		return nil, err
	}
	loadOpts := config.Options{DataDir: p.DataDir, HomeDir: opts.Env.HomeDir}
	cfg, err := config.Load(ctx, p.ConfigFile, loadOpts)
	if err != nil {
		return nil, err
	}

	ln, err := httpd.Listen(ctx, cfg.Server.Listen)
	if errors.Is(err, httpd.ErrAddrInUse) {
		return nil, fmt.Errorf("%s is in use: daemon already running? %w", cfg.Server.Listen, err)
	}
	if err != nil {
		return nil, err
	}
	var cleanup []func() error
	cleanup = append(cleanup, ln.Close)
	defer func() {
		if err != nil {
			for i := len(cleanup) - 1; i >= 0; i-- {
				_ = cleanup[i]()
			}
		}
	}()

	st, err := drivers.Open(ctx, cfg.Storage.Driver, cfg.Storage.DSN)
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}
	cleanup = append(cleanup, st.Close)
	userID, err := st.EnsureUser(ctx)
	if err != nil {
		return nil, fmt.Errorf("ensure user: %w", err)
	}
	sealer, source, err := secrets.Load(ctx, secrets.KeySources{
		Getenv:   opts.Env.Getenv,
		Keychain: opts.Keychain,
		KeyFile:  p.KeyFile(),
		Logger:   log,
	})
	if errors.Is(err, secrets.ErrNoKey) {
		return nil, fmt.Errorf("master key: %w: run `wayfindr init` first", err)
	}
	if err != nil {
		return nil, fmt.Errorf("master key: %w", err)
	}
	log.Info().Str("source", string(source)).Msg("master key loaded")
	token, err := clienttoken.Read(ctx, opts.Env, p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("client token: %w: run `wayfindr init` first", err)
	}
	if err != nil {
		return nil, fmt.Errorf("client token: %w", err)
	}

	// The bound address, not the configured one: they differ for port 0,
	// and the Host guard accepts both names of a loopback address.
	addr := ln.Addr().String()
	lookupEnv := opts.LookupEnv
	if lookupEnv == nil {
		lookupEnv = os.LookupEnv
	}
	resolver := resolve.New(userID, lookupEnv, st, sealer, log)
	authURL := func(c string) string { return "http://" + addr + "/auth/" + c }

	// Shutdown cancels hardStop once the drain is over or has timed out:
	// it ends the requests still running, and the background reconnects.
	hardStop, stop := context.WithCancel(context.Background())
	cleanup = append(cleanup, func() error { stop(); return nil })
	bg := &background{}
	recs := newRecoveries()
	// The broker reports a changed credential, and the manager reconnects
	// the connector; once it is ready, the syncer syncs it, so an auth
	// flow's long-poll reports its tools (design §8). In the background:
	// the broker calls it from the browser's callback request, which must
	// not wait on a connect. Nothing calls it before Serve, so manager and
	// syncer are set by then.
	var (
		manager *upstream.Manager
		syncer  *catalog.Syncer
	)
	onCredentialChanged := func(c string) {
		rec := recs.start(c)
		bg.Go(func() {
			s := manager.CredentialChanged(hardStop, c)
			if s.State == upstream.StateReady {
				if err := syncer.Sync(hardStop, c); err != nil {
					log.Warn().Err(err).Str("connector", c).Msg("catalog sync after credential change")
				}
			}
			rec.finish(s)
			log.Info().Str("connector", c).Str("state", string(s.State)).Str("kind", string(s.Kind)).
				Msg("connector reconnected after credential change")
		})
	}
	broker := auth.NewBroker(auth.BrokerOptions{
		Store:    st,
		Sealer:   sealer,
		Resolver: resolver,
		Logger:   log,
		UserID:   userID,
		Listen:   addr,

		OnCredentialChanged: onCredentialChanged,
	})
	// The manager reports tool changes to the syncer, and the syncer lists
	// tools through the manager. The hook first fires in Serve's initial
	// apply, after syncer is set.
	hookCtx := context.WithoutCancel(ctx)
	manager = upstream.New(upstream.Options{
		Logger:         log,
		Resolver:       resolver,
		Version:        opts.Version,
		OnToolsChanged: func(c string) { syncer.Request(hookCtx, c) },
		AuthTransport:  broker.Transport,
		AuthURL:        authURL,
	})
	cleanup = append(cleanup, manager.Close)
	// No embedder yet in the syncer or the gateway: the initial apply sets
	// one client in both, as every reload that changes [embedding] does.
	syncer = catalog.New(catalog.Options{Lister: manager, Store: st, UserID: userID, Logger: log})
	gw := gateway.New(gateway.Options{
		Upstreams: manager,
		Catalog:   st,
		UserID:    userID,
		Logger:    log,
		Version:   opts.Version,
	})
	// The startup config, from before the server serves: Serve's initial
	// apply records it again, but a status request may come first.
	cfgState := &configState{}
	cfgState.applying(cfg)

	pages := auth.NewPages(broker, cfgState.connector)

	server, err := httpd.NewServer(ln, httpd.Config{
		Token:   token,
		Version: opts.Version,
		Logger:  log,
		Handlers: stoppableHandlers(hardStop.Done(), httpd.Handlers{
			MCP:           gw,
			AuthConfirm:   http.HandlerFunc(pages.Confirm),
			AuthStart:     http.HandlerFunc(pages.Start),
			OAuthCallback: http.HandlerFunc(broker.HandleCallback),
			Admin: admin.New(admin.Options{
				Upstreams: manager,
				Store:     st,
				UserID:    userID,
				// The AAD the resolver opens with (design §7.1).
				Seal: func(name string, value []byte) []byte {
					return sealer.Seal(value, resolve.SecretAAD(userID, name))
				},
				Config:      cfgState.snapshot,
				Flows:       authFlows{broker: broker, lookup: cfgState.connector, recoveries: recs},
				Credentials: credentials{broker: broker, recoveries: recs},
				Logger:      log,
			}),
		}),
	})
	if err != nil {
		return nil, err
	}
	return &Daemon{
		cfgState: cfgState,
		log:      log,
		paths:    p,
		loadOpts: loadOpts,
		initial:  cfg,
		store:    st,
		userID:   userID,
		manager:  manager,
		syncer:   syncer,
		gateway:  gw,
		server:   server,
		resolver: resolver,
		poller:   newPoller(opts.Clock, opts.Jitter, manager.Status, syncer.Sync, log),
		stop:     stop,

		background:          bg,
		onCredentialChanged: onCredentialChanged,
		broker:              broker,
	}, nil
}

// Addr is the address the daemon listens on.
func (d *Daemon) Addr() net.Addr { return d.server.Addr() }

// Serve serves HTTP, applies the startup config, which connects every
// connector in parallel and syncs each into the catalog, polls the HTTP
// connectors each refresh_interval, and serves until ctx ends. It then
// shuts the daemon down (design §7.8 step 4): it stops the poll, stops
// accepting connections, drains in-flight requests for up to 10s, stops the
// syncer, closes every upstream (stopping stdio children), and closes the
// store. No goroutine it started outlives it. Call it once.
func (d *Daemon) Serve(ctx context.Context) error {
	// Before serving, so no request finds the tools of a connector removed
	// while the daemon was stopped.
	d.dropStaleCatalogs(ctx)
	served := make(chan error, 1)
	go func() { served <- d.server.Serve() }()
	d.log.Info().Str("listen", d.Addr().String()).Msg("daemon listening")

	// The watch starts before the startup apply, so an edit made while it
	// connects is queued, and is reloaded once it is done.
	cw := d.watchConfig()
	d.Reload(ctx, d.initial)
	stopWatch := d.reloadOnChange(ctx, cw)
	stopPoll := d.pollConnectors(ctx)

	var serveErr error
	select {
	case <-ctx.Done():
		d.log.Info().Msg("daemon shutting down")
	case serveErr = <-served:
		served = nil
		d.log.Error().Err(serveErr).Msg("http server stopped")
	}
	// No reload may start once shutdown has begun, and no poll.
	stopWatch()
	stopPoll()
	return errors.Join(serveErr, d.shutdown(ctx, served))
}

// dropStaleCatalogs drops the catalog of every connector that has tools in
// the store but is not in the startup config: one removed from the config
// while the daemon was stopped, which the startup apply, a diff from no
// config, never sees as removed. Credentials stay; the status lists them as
// orphaned. A failure is logged, and the next startup tries again.
func (d *Daemon) dropStaleCatalogs(ctx context.Context) {
	counts, err := d.store.ToolCounts(ctx, d.userID)
	if err != nil {
		d.log.Error().Err(err).Msg("list catalog connectors at startup")
		return
	}
	for _, c := range slices.Sorted(maps.Keys(counts)) {
		if _, ok := d.initial.Connectors[c]; ok {
			continue
		}
		if err := d.syncer.Remove(ctx, c); err != nil {
			d.log.Error().Err(err).Str("connector", c).Msg("drop removed connector from catalog")
			continue
		}
		d.log.Info().Str("connector", c).Msg("dropped catalog of connector no longer configured")
	}
}

// shutdown releases everything New opened, in the order of design §7.8.
// served is the Serve goroutine's result, or nil if it has returned.
func (d *Daemon) shutdown(ctx context.Context, served <-chan error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = true
	ctx = context.WithoutCancel(ctx)

	var errs []error
	drain, cancel := context.WithTimeout(ctx, drainTimeout)
	err := d.server.Shutdown(drain)
	cancel()
	if err != nil {
		d.log.Warn().Err(err).Msg("drain timed out; cancelling remaining requests")
		d.stop()
		// Best effort: the requests were cancelled, and the process is
		// about to exit anyway.
		grace, cancel := context.WithTimeout(ctx, stopGrace)
		if err := d.server.Shutdown(grace); err != nil {
			d.log.Warn().Err(err).Msg("requests still running after cancel")
		}
		cancel()
	}
	d.stop()
	if served != nil {
		if err := <-served; err != nil {
			errs = append(errs, err)
		}
	}
	// stop has cancelled the background reconnects; they return once
	// their connects have given up, before the manager closes under them.
	d.background.Close()

	// The syncer first, then the manager, then the store they write to.
	// The SDK's session close waits for the requests in flight on it, so
	// the manager can close only once no sync is listing tools; and once
	// the syncer has closed, the OnToolsChanged hook requests nothing.
	//
	// Close cancels the running syncs; a sync still running past the
	// timeout has a lister or store that ignores the cancellation. The
	// store must outlive every sync, so shutdown then waits for them
	// without bound rather than close the store under a write.
	wait, cancel := context.WithTimeout(ctx, syncerCloseTimeout)
	timedOut := d.syncer.Close(wait)
	cancel()
	if timedOut != nil {
		d.log.Warn().Err(timedOut).Msg("catalog syncs still running after cancel; waiting for them")
		if err := d.syncer.Close(ctx); err != nil {
			errs = append(errs, fmt.Errorf("close syncer: %w", err))
		}
	}
	if err := d.manager.Close(); err != nil {
		errs = append(errs, fmt.Errorf("close upstreams: %w", err))
	}
	if err := d.store.Close(); err != nil {
		errs = append(errs, fmt.Errorf("close store: %w", err))
	}
	d.log.Info().Msg("daemon stopped")
	return errors.Join(errs...)
}

// Reload makes next the current config (design §7.8 step 2). It diffs once
// against the current config and acts on that one Changes: the manager
// stops the removed connectors, the syncer then drops their catalogs (their
// credentials stay), the manager applies the rest, a changed [embedding]
// swaps the embedder, and keys that need a restart are logged. Serve's
// startup apply is a Reload from no config, and the config watcher's
// reloads follow it. Reload after shutdown has begun does nothing.
//
// next must be a valid config loaded with LoadOptions; an invalid one is
// the caller's to log and record, and the current config keeps running.
func (d *Daemon) Reload(ctx context.Context, next *config.Config) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	ch := config.Diff(d.cfg, next)
	for _, key := range ch.RestartRequired {
		d.log.Warn().Str("key", key).Msg("config change takes effect on restart")
	}
	// Before Apply, which waits for connects while the status is served:
	// the status must not list a configured connector's credential as
	// orphaned meanwhile.
	d.cfgState.applying(next)
	// A late callback must not store a token for a connector that is gone,
	// or bind one to its old url.
	for _, c := range slices.Concat(ch.Removed, ch.URLChanged) {
		d.broker.CancelFlows(c)
	}
	// Removed connectors go first, and their catalogs with them, so their
	// tools leave search before Apply waits for the others to connect.
	d.manager.Apply(ctx, next.Connectors, config.Changes{Removed: ch.Removed})
	for _, c := range ch.Removed {
		// Not cancelled by shutdown: the connector is gone, and a catalog
		// left behind would outlive the daemon.
		if err := d.syncer.Remove(context.WithoutCancel(ctx), c); err != nil {
			d.log.Error().Err(err).Str("connector", c).Msg("drop removed connector from catalog")
		}
	}
	rest := ch
	rest.Removed = nil
	d.manager.Apply(ctx, next.Connectors, rest)
	if ch.EmbeddingChanged {
		d.setEmbedder(ctx, next.Embedding)
	}
	d.poller.apply(next, ch)
	d.cfg = next
}

// configState is the config's part of the admin status: the connectors the
// running config names and why the last reload failed. It has its own
// lock, so a status request never waits for a Reload that is connecting.
// The running config is the one being applied, from before the apply
// starts.
type configState struct {
	mu         sync.Mutex
	connectors []string
	// configs are the running config's connectors, for the auth flow,
	// which the broker keeps no copy of.
	configs config.Connectors
	// err is why the last reload failed; a successful Reload clears it.
	err string
}

func (s *configState) snapshot() admin.ConfigState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return admin.ConfigState{Connectors: slices.Clone(s.connectors), ConfigError: s.err}
}

// applying records cfg as the running config, as its apply begins.
func (s *configState) applying(cfg *config.Config) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.connectors = slices.Sorted(maps.Keys(cfg.Connectors))
	s.configs = cfg.Connectors
	s.err = ""
}

// connector returns the running config of the connector called name.
func (s *configState) connector(name string) (config.Connector, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.configs[name]
	return c, ok
}

// failed records why a reload failed; the running config is unchanged.
func (s *configState) failed(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err.Error()
}

// setEmbedder gives the catalog and the gateway's query embedding one
// client for e, or removes it from both when there is none. Each receives
// an untyped nil then, never a nil *embed.Client.
func (d *Daemon) setEmbedder(ctx context.Context, e *config.Embedding) {
	var (
		forCatalog catalog.Embedder
		forQueries gateway.Embedder
		timeout    time.Duration
	)
	if c := d.embedder(ctx, e); c != nil {
		forCatalog, forQueries, timeout = c, c, e.Timeout.Duration
	}
	d.syncer.SetEmbedder(ctx, forCatalog)
	d.gateway.SetEmbedder(forQueries, timeout)
}

// LoadOptions are the options a reload passes to config.Load, the same as
// startup's.
func (d *Daemon) LoadOptions() config.Options { return d.loadOpts }

// ConfigFile is the path of the config file the daemon loaded.
func (d *Daemon) ConfigFile() string { return d.paths.ConfigFile }

// embedder builds the embedding client for e. It returns nil when e is nil
// or the client can't be built; search is then lexical only.
func (d *Daemon) embedder(ctx context.Context, e *config.Embedding) *embed.Client {
	if e == nil {
		return nil
	}
	key, err := e.APIKey.Resolve(ctx, d.resolver)
	if err != nil {
		d.log.Error().Err(err).Msg("embedding api_key unresolved; search is lexical only")
		return nil
	}
	c, err := embed.New(embed.Config{BaseURL: e.BaseURL, Model: e.Model, Dimensions: e.Dimensions, APIKey: key}, &http.Client{}, d.log)
	if err != nil {
		d.log.Error().Err(err).Msg("embedding client; search is lexical only")
		return nil
	}
	return c
}

// stoppableHandlers wraps every handler in h in stoppable, so no request
// outlives the hard stop: not a long-lived stream, and not an admin request
// waiting on an upstream connect, which would hold the connector and stall
// the manager's close. A nil handler stays nil, so httpd still answers 501.
// A new field of httpd.Handlers must be added here.
func stoppableHandlers(stop <-chan struct{}, h httpd.Handlers) httpd.Handlers {
	wrap := func(next http.Handler) http.Handler {
		if next == nil {
			return nil
		}
		return stoppable{next: next, stop: stop}
	}
	return httpd.Handlers{
		MCP:           wrap(h.MCP),
		AuthConfirm:   wrap(h.AuthConfirm),
		AuthStart:     wrap(h.AuthStart),
		OAuthCallback: wrap(h.OAuthCallback),
		Admin:         wrap(h.Admin),
	}
}

// background runs work the daemon starts on its own, outside any request,
// such as the reconnect after a credential change, so that none outlives
// Serve: its tasks run under a context shutdown cancels (hardStop), and
// shutdown's Close waits for them.
type background struct {
	// mu guards closed, so no task starts once Close is waiting.
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

// Go runs f in a goroutine. After Close it does nothing.
func (b *background) Go(f func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.wg.Go(f)
}

// Close refuses new tasks and waits for the running ones. Cancel their
// context first, or it waits for them to finish on their own.
func (b *background) Close() {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	b.wg.Wait()
}

// stoppable cancels its requests' contexts when stop is closed, so a
// request still running after the drain returns.
type stoppable struct {
	next http.Handler
	stop <-chan struct{}
}

func (s stoppable) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go func() {
		select {
		case <-s.stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	s.next.ServeHTTP(w, r.WithContext(ctx))
}
