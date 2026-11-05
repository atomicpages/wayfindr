package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/atomicpages/wayfindr/internal/upstream"
)

// MaxFlowWait caps the ?wait= of GET /admin/auth/flows/{id}.
const MaxFlowWait = 60 * time.Second

// FlowState is where an auth flow stands, as the admin API reports it.
type FlowState string

// Flow states.
const (
	// FlowPending: the browser has not come back yet, or the connector's
	// reconnect after it did has not settled.
	FlowPending FlowState = "pending"
	// FlowDone: the token is stored and the connector has reconnected;
	// AuthFlowStatus.Result is its row.
	FlowDone FlowState = "done"
	// FlowFailed: the flow failed; AuthFlowStatus.Advice says why.
	FlowFailed FlowState = "failed"
	// FlowExpired: the browser did not come back in time.
	FlowExpired FlowState = "expired"
)

// AuthFlow is the response to POST /admin/auth/{connector}.
type AuthFlow struct {
	FlowID       string    `json:"flow_id"`
	Connector    string    `json:"connector"`
	AuthorizeURL string    `json:"authorize_url"`
	ExpiresAt    time.Time `json:"expires_at"`
}

// AuthFlowStatus is the response to GET /admin/auth/flows/{id}.
type AuthFlowStatus struct {
	FlowID    string    `json:"flow_id"`
	Connector string    `json:"connector"`
	State     FlowState `json:"state"`
	// Advice says why a failed or expired flow ended and how to retry.
	Advice *Advice `json:"advice,omitempty"`
	// Result is the connector's row once the flow is done: its state after
	// the reconnect the new token started, and its tools.
	Result *Connector `json:"result,omitempty"`
}

// FlowReport is how a flow stands, as Flows reports it.
type FlowReport struct {
	Connector string
	State     FlowState
	// Advice is set for a failed or expired flow.
	Advice *Advice
	// Status is the connector's status after its reconnect, for a done flow.
	Status *upstream.ConnectorStatus
}

// Flows starts and waits on auth flows. The daemon adapts the auth broker
// to it; admin cannot import auth (design §2).
type Flows interface {
	// StartFlow starts the authorization-code flow of connector. An error
	// that is a *FlowError is answered with its status and advice; any
	// other is a 500.
	StartFlow(ctx context.Context, connector string) (AuthFlow, error)
	// WaitFlow waits until the flow called id has ended, or ctx ends, and
	// reports it; a flow still running then is pending. It reports false
	// for an id it doesn't know.
	WaitFlow(ctx context.Context, id string) (FlowReport, bool)
}

// FlowError is a flow that cannot start, with the HTTP status that says
// whose problem it is and the advice for the user.
type FlowError struct {
	Status int
	Advice Advice
}

func (e *FlowError) Error() string {
	msg := e.Advice.Summary
	for _, s := range []string{e.Advice.Action, e.Advice.Link} {
		if s != "" {
			msg += "\n" + s
		}
	}
	return msg
}

// startAuth serves POST /admin/auth/{connector}.
func (a api) startAuth(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("connector")
	if a.Flows == nil {
		http.Error(w, "auth flows are not available", http.StatusNotImplemented)
		return
	}
	f, err := a.Flows.StartFlow(r.Context(), name)
	if fe := (*FlowError)(nil); errors.As(err, &fe) {
		http.Error(w, fe.Error(), fe.Status)
		return
	}
	if err != nil {
		a.Logger.Error().Err(err).Str("connector", name).Msg("start auth flow")
		http.Error(w, "starting the auth flow failed; see the daemon log", http.StatusInternalServerError)
		return
	}
	writeJSON(w, f)
}

// waitAuth serves GET /admin/auth/flows/{id}?wait=<duration>: it waits up
// to wait (none by default, at most MaxFlowWait) for the flow to end.
func (a api) waitAuth(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if a.Flows == nil {
		http.Error(w, "auth flows are not available", http.StatusNotImplemented)
		return
	}
	var wait time.Duration
	if s := r.URL.Query().Get("wait"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d < 0 {
			http.Error(w, fmt.Sprintf("wait %.32q is not a duration such as 30s", s), http.StatusBadRequest)
			return
		}
		wait = min(d, MaxFlowWait)
	}
	ctx, cancel := context.WithTimeout(r.Context(), wait)
	defer cancel()
	rep, ok := a.Flows.WaitFlow(ctx, id)
	if !ok {
		http.Error(w, "no such auth flow; it may have ended long ago", http.StatusNotFound)
		return
	}
	out := AuthFlowStatus{FlowID: id, Connector: rep.Connector, State: rep.State, Advice: rep.Advice}
	if rep.Status != nil {
		// The context of the request, not the wait: the rows are read after
		// the wait has ended.
		rows := a.rows(r.Context(), []upstream.ConnectorStatus{*rep.Status})
		out.Result = &rows[0]
	}
	writeJSON(w, out)
}
