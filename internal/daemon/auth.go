package daemon

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/auth"
	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// recoveries tracks the recovery each credential change starts: the
// broker's OnCredentialChanged has the manager reconnect the connector
// and, once it is ready, the syncer sync it. An auth flow's long-poll
// waits for the recovery its stored token started, so it reports the
// connector as that one path left it, without a second reconnect.
type recoveries struct {
	mu sync.Mutex
	// latest is each connector's most recent recovery.
	latest map[string]*recovery
}

// recovery is one credential change's reconnect and sync.
type recovery struct {
	done chan struct{}
	// status is the connector's status once done is closed.
	status upstream.ConnectorStatus
}

func newRecoveries() *recoveries { return &recoveries{latest: map[string]*recovery{}} }

// start records a recovery of connector as its latest.
func (r *recoveries) start(connector string) *recovery {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec := &recovery{done: make(chan struct{})}
	r.latest[connector] = rec
	return rec
}

// finish records how the recovery left the connector.
func (rec *recovery) finish(s upstream.ConnectorStatus) {
	rec.status = s
	close(rec.done)
}

// wait waits for connector's latest recovery and returns its status. It
// reports false if there is none, or ctx ends first.
func (r *recoveries) wait(ctx context.Context, connector string) (upstream.ConnectorStatus, bool) {
	r.mu.Lock()
	rec, ok := r.latest[connector]
	r.mu.Unlock()
	if !ok {
		return upstream.ConnectorStatus{}, false
	}
	select {
	case <-rec.done:
		return rec.status, true
	case <-ctx.Done():
		return upstream.ConnectorStatus{}, false
	}
}

// authFlows adapts the broker to admin.Flows: it finds the connector in
// the running config, which the broker keeps no copy of, and reports a
// done flow once the recovery its token started has settled.
type authFlows struct {
	broker     *auth.Broker
	lookup     func(name string) (config.Connector, bool)
	recoveries *recoveries
}

func (f authFlows) StartFlow(ctx context.Context, name string) (admin.AuthFlow, error) {
	c, ok := f.lookup(name)
	if !ok {
		return admin.AuthFlow{}, &admin.FlowError{Status: http.StatusNotFound, Advice: admin.Advice{
			Summary: fmt.Sprintf("No connector named %q is configured.", name),
			Action:  "Check the name with `wayfindr status`.",
		}}
	}
	if !c.UsesOAuth() {
		return admin.AuthFlow{}, &admin.FlowError{Status: http.StatusBadRequest, Advice: admin.Advice{
			Summary: name + " does not use OAuth: it has no [auth] table of type \"oauth\".",
			Action:  "Add one to authorize it through Wayfindr, or put its API key in headers.",
		}}
	}
	fl, err := f.broker.StartFlow(ctx, c)
	if e, ok := auth.AsError(err); ok {
		return admin.AuthFlow{}, &admin.FlowError{Status: flowStatus(e.Kind), Advice: adminAdvice(auth.Advise(e))}
	}
	if err != nil {
		return admin.AuthFlow{}, err
	}
	return admin.AuthFlow{FlowID: fl.ID, Connector: fl.Connector, AuthorizeURL: fl.AuthorizeURL, ExpiresAt: fl.ExpiresAt.UTC()}, nil
}

// flowStatus is the HTTP status of a flow that cannot start: the user's
// to fix, the authorization server's fault, or Wayfindr's.
func flowStatus(k auth.Kind) int {
	switch k {
	case auth.KindNeedsAuth, auth.KindConfig:
		return http.StatusConflict
	case auth.KindUnreachable, auth.KindMalformed:
		return http.StatusBadGateway
	case auth.KindInternal:
		return http.StatusInternalServerError
	}
	return http.StatusInternalServerError
}

func adminAdvice(a auth.Advice) admin.Advice {
	return admin.Advice{Summary: a.Summary, Action: a.Action, Link: a.Link}
}

func (f authFlows) WaitFlow(ctx context.Context, id string) (admin.FlowReport, bool) {
	res, ok := f.broker.WaitFlow(ctx, id)
	if !ok {
		return admin.FlowReport{}, false
	}
	rep := admin.FlowReport{Connector: res.Connector, State: admin.FlowPending}
	switch res.State {
	case auth.FlowPending:
	case auth.FlowDone:
		// Until the reconnect settles the flow reads as pending: the caller
		// polls again.
		if s, ok := f.recoveries.wait(ctx, res.Connector); ok {
			rep.State, rep.Status = admin.FlowDone, &s
		}
	case auth.FlowFailed, auth.FlowExpired:
		rep.State = admin.FlowFailed
		if res.State == auth.FlowExpired {
			rep.State = admin.FlowExpired
		}
		if e, ok := auth.AsError(res.Err); ok {
			a := adminAdvice(auth.Advise(e))
			rep.Advice = &a
		}
	}
	return rep, true
}

// credentials adapts the broker to admin.Credentials. A revoke reports the
// connector once the recovery its deleted credential started has settled,
// in needs_auth, as an auth flow does.
type credentials struct {
	broker     *auth.Broker
	recoveries *recoveries
}

func (c credentials) Revoke(ctx context.Context, name string) (admin.RevokeReport, error) {
	found, err := c.broker.Revoke(ctx, name)
	if err != nil || !found {
		return admin.RevokeReport{}, err
	}
	rep := admin.RevokeReport{Found: true}
	// The broker started the recovery before Revoke returned.
	if s, ok := c.recoveries.wait(ctx, name); ok && s.Kind != upstream.KindUnknownConnector {
		rep.Status = &s
	}
	return rep, nil
}

func (c credentials) TokenExpiry(ctx context.Context, name string) (time.Time, error) {
	return c.broker.TokenExpiry(ctx, name)
}
