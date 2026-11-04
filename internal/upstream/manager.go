// Package upstream owns the daemon's live connections to connectors: their
// lifecycle, their state (GLOSSARY.md, "Connector states"), and the SDK
// client each one speaks through (docs/design.md §7.2).
//
// The package sits below daemon. It reports upward only through the
// callbacks in [Options], which daemon wires up.
package upstream

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/config"
)

// Options configures a Manager.
type Options struct {
	// Logger receives connector lifecycle logs.
	Logger zerolog.Logger
	// Resolver resolves ${env:…} and ${secret:…} references each time a
	// transport is built, so a changed secret takes effect on the next
	// connect without a reload.
	Resolver config.Resolver
	// Version is the Wayfindr version sent to upstreams as clientInfo. Empty
	// means "dev".
	Version string

	// OnToolsChanged is called when a connector's tool list may have changed
	// (an upstream list_changed notification). Optional.
	OnToolsChanged func(connector string)
	// OnStateChanged is called each time a connector enters a new state,
	// including the first (starting). Calls for one connector are made in
	// order, one at a time; calls for different connectors may run
	// concurrently. It must return quickly and must not call Apply or
	// Close. Optional.
	OnStateChanged func(connector string, s State)
}

// ConnectorStatus is one connector's row in Status.
type ConnectorStatus struct {
	Connector string
	State     State
	// Reason says why the connector is not ready, in words a user can act
	// on. It never contains a resolved secret, header value, or URL query.
	Reason string
	// Since is when the connector entered State.
	Since time.Time
}

// Manager holds one upstream per connector.
type Manager struct {
	log            zerolog.Logger
	resolver       config.Resolver
	impl           *mcp.Implementation
	onToolsChanged func(connector string)
	onStateChanged func(connector string, s State)

	// applyMu serializes Apply and Close, and guards applied.
	applyMu sync.Mutex
	applied config.Connectors

	// mu guards the connectors map. Each connector guards itself.
	mu         sync.Mutex
	connectors map[string]*connector
}

// New returns a Manager with no connectors. Call Apply to add them.
func New(opts Options) *Manager {
	version := opts.Version
	if version == "" {
		version = "dev"
	}
	return &Manager{
		log:            opts.Logger,
		resolver:       opts.Resolver,
		impl:           &mcp.Implementation{Name: "wayfindr", Version: version},
		onToolsChanged: opts.OnToolsChanged,
		onStateChanged: opts.OnStateChanged,
		connectors:     map[string]*connector{},
	}
}

// Apply makes the manager's connectors match set: it adds new connectors,
// removes missing ones, and reconnects changed ones, classifying the change
// with config.Diff against the previous Apply.
//
// A connector whose url changed and that uses OAuth goes to needs_auth
// without connecting, because its tokens are bound to the old url. Every
// other added or changed connector enters starting and is connected; the
// connects run in parallel, and Apply returns when each has settled or ctx
// is done. Unchanged connectors are left alone.
func (m *Manager) Apply(ctx context.Context, set config.Connectors) {
	m.applyMu.Lock()
	defer m.applyMu.Unlock()

	ch := config.Diff(&config.Config{Connectors: m.applied}, &config.Config{Connectors: set})

	for _, name := range ch.Removed {
		m.remove(name)
	}

	var connect []*connector
	for _, name := range ch.Added {
		c := &connector{name: name}
		m.mu.Lock()
		m.connectors[name] = c
		m.mu.Unlock()
		m.reconfigure(c, set[name], EventConfigured, "")
		connect = append(connect, c)
	}
	for _, name := range ch.URLChanged {
		c := m.lookup(name)
		if set[name].Auth != nil {
			m.reconfigure(c, set[name], EventURLChanged, "url changed; run `wayfindr auth "+name+"`")
			continue
		}
		m.reconfigure(c, set[name], EventConfigured, "")
		connect = append(connect, c)
	}
	for _, name := range ch.Changed {
		c := m.lookup(name)
		m.reconfigure(c, set[name], EventConfigured, "")
		connect = append(connect, c)
	}
	m.applied = maps.Clone(set)

	var wg sync.WaitGroup
	for _, c := range connect {
		wg.Go(func() {
			// The outcome is recorded in the connector's state.
			_, _ = m.session(ctx, c)
		})
	}
	wg.Wait()
}

// Status returns every connector's state, sorted by connector name.
func (m *Manager) Status() []ConnectorStatus {
	m.mu.Lock()
	cs := slices.Collect(maps.Values(m.connectors))
	m.mu.Unlock()

	out := make([]ConnectorStatus, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.status())
	}
	slices.SortFunc(out, func(a, b ConnectorStatus) int { return strings.Compare(a.Connector, b.Connector) })
	return out
}

// Close closes every upstream (stopping stdio children) and removes every
// connector.
func (m *Manager) Close() error {
	m.applyMu.Lock()
	defer m.applyMu.Unlock()

	m.mu.Lock()
	cs := m.connectors
	m.connectors = map[string]*connector{}
	m.mu.Unlock()
	m.applied = nil

	var errs []error
	for _, c := range cs {
		c.mu.Lock()
		errs = append(errs, c.closeSession())
		c.mu.Unlock()
	}
	return errors.Join(errs...)
}

func (m *Manager) lookup(name string) *connector {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.connectors[name]
}

// remove deletes a connector and closes its upstream.
func (m *Manager) remove(name string) {
	m.mu.Lock()
	c := m.connectors[name]
	delete(m.connectors, name)
	m.mu.Unlock()
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.closeSession(); err != nil {
		m.log.Debug().Str("connector", name).Err(err).Msg("close upstream")
	}
	m.log.Info().Str("connector", name).Msg("connector removed")
}

// reconfigure replaces c's config, drops its upstream, and applies event.
func (m *Manager) reconfigure(c *connector, cfg config.Connector, event Event, reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.closeSession(); err != nil {
		m.log.Debug().Str("connector", c.name).Err(err).Msg("close upstream")
	}
	c.cfg = cfg
	m.transition(c, event, reason)
}

// session returns c's upstream session, connecting first if there is none.
// This is the per-connector mutex's whole job (design §7.2): only one
// goroutine creates a connector's session.
func (m *Manager) session(ctx context.Context, c *connector) (*mcp.ClientSession, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.session != nil {
		return c.session, nil
	}

	d, err := m.dial(ctx, c.name, c.cfg)
	if err != nil {
		m.fail(ctx, c, err, d.redact)
		return nil, err
	}
	client := mcp.NewClient(m.impl, m.clientOptions(c.name))
	s, err := client.Connect(ctx, d.transport, nil)
	if err != nil {
		m.fail(ctx, c, err, d.redact)
		return nil, err
	}
	c.session = s
	m.transition(c, EventSynced, "")
	return s, nil
}

// clientOptions are the SDK client options for one connector. The client
// advertises no capabilities (the SDK default would advertise roots) and
// registers no sampling or elicitation handlers, and multi round-trip
// handling is off: Wayfindr can't put an upstream's questions to the user.
func (m *Manager) clientOptions(connector string) *mcp.ClientOptions {
	opts := &mcp.ClientOptions{
		Capabilities:   &mcp.ClientCapabilities{},
		MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true},
	}
	if m.onToolsChanged != nil {
		opts.ToolListChangedHandler = func(context.Context, *mcp.ToolListChangedRequest) {
			m.onToolsChanged(connector)
		}
	}
	return opts
}

// fail records a failed connect in c's state. A cancelled ctx says nothing
// about the upstream, so it leaves the state alone.
func (m *Manager) fail(ctx context.Context, c *connector, err error, redact func(string) string) {
	if ctx.Err() != nil {
		return
	}
	event, reason := classify(err)
	m.transition(c, event, redact(reason))
}

// classify maps a connect error to the event it means for the connector.
func classify(err error) (Event, string) {
	var rerr *config.ResolveError
	if errors.As(err, &rerr) && errors.Is(err, config.ErrNotFound) {
		return EventAuthConfigError, "missing " + rerr.Ref.String()
	}
	var terr *config.TemplateError
	if errors.As(err, &terr) {
		return EventAuthConfigError, err.Error()
	}
	return EventTransportError, err.Error()
}

// transition applies event to c. The caller holds c.mu, which keeps one
// connector's transitions, and its OnStateChanged calls, in order.
func (m *Manager) transition(c *connector, event Event, reason string) {
	c.stateMu.Lock()
	from := c.state
	to, ok := Transition(from, event)
	if !ok {
		c.stateMu.Unlock()
		m.log.Debug().Str("connector", c.name).Str("state", string(from)).
			Stringer("event", event).Msg("connector event ignored")
		return
	}
	c.state, c.reason = to, reason
	if to != from {
		c.since = time.Now()
	}
	c.stateMu.Unlock()

	if to == from {
		return
	}
	l := m.log.Info()
	if to != StateReady && to != StateStarting {
		l = m.log.Warn()
	}
	l.Str("connector", c.name).Str("state", string(to)).Str("reason", reason).Msg("connector state changed")
	if m.onStateChanged != nil {
		m.onStateChanged(c.name, to)
	}
}

// connector is one configured upstream.
type connector struct {
	name string

	// mu guards session creation: cfg and session.
	mu      sync.Mutex
	cfg     config.Connector
	session *mcp.ClientSession

	// stateMu guards the state fields, so Status never waits on a connect.
	stateMu sync.Mutex
	state   State
	reason  string
	since   time.Time
}

func (c *connector) status() ConnectorStatus {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return ConnectorStatus{Connector: c.name, State: c.state, Reason: c.reason, Since: c.since}
}

// closeSession closes c's upstream, if any. The caller holds c.mu.
func (c *connector) closeSession() error {
	if c.session == nil {
		return nil
	}
	err := c.session.Close()
	c.session = nil
	return err
}
