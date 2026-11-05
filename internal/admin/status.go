package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// Status is the body of GET /admin/status.
type Status struct {
	// Connectors are the configured connectors, sorted by name.
	Connectors []Connector `json:"connectors"`
	// OrphanedCredentials names, sorted, the connectors that have a stored
	// credential but are no longer in the config. Removing a connector
	// keeps its credential (design §7.8), so these linger until revoked.
	OrphanedCredentials []string `json:"orphaned_credentials"`
	// ConfigError is why the daemon's last config reload failed, while the
	// last good config keeps running; empty when the running config is the
	// file's.
	ConfigError string `json:"config_error,omitempty"`
}

// Connector is one connector's row: in Status, and in every response that
// reports how a connector came out of something the user did (SecretSet's
// Retried). Upstream's vocabulary (Kind, Case, Ref) and the technical
// Reason stay out of it: a user reads Advice, and the daemon log has the
// rest.
type Connector struct {
	Name  string         `json:"name"`
	State upstream.State `json:"state"`
	// Since is when the connector entered State, in UTC.
	Since time.Time `json:"since"`
	// Advice says what the connector's state means and how to fix it
	// (upstream.ConnectorStatus.Advice); absent once it is ready.
	Advice *Advice `json:"advice,omitempty"`
	// Tools is the number of the connector's catalog entries.
	Tools int `json:"tools"`
	// LastSync is the connector's last recorded sync; absent before the
	// first.
	LastSync *Sync `json:"last_sync,omitempty"`
	// TokenExpiresAt is when the connector's OAuth access token expires,
	// in UTC; absent when it has none or the expiry is unknown.
	TokenExpiresAt *time.Time `json:"token_expires_at,omitempty"`
}

// Advice is upstream.Advice as JSON: a summary, the action that fixes it,
// and the link that starts the auth flow when there is one.
type Advice struct {
	Summary string `json:"summary"`
	Action  string `json:"action,omitempty"`
	Link    string `json:"link,omitempty"`
}

// Sync is a connector's last recorded sync.
type Sync struct {
	At time.Time `json:"at"`
	// Error is why the sync failed; empty when it succeeded.
	Error string `json:"error,omitempty"`
}

// status serves GET /admin/status.
func (a api) status(w http.ResponseWriter, r *http.Request) {
	s, err := a.readStatus(r.Context())
	if err != nil {
		a.Logger.Error().Err(err).Msg("admin status")
		http.Error(w, "status unavailable; see the daemon log", http.StatusInternalServerError)
		return
	}
	writeJSON(w, s)
}

func (a api) readStatus(ctx context.Context) (Status, error) {
	cfg := a.Config()
	counts, err := a.Store.ToolCounts(ctx, a.UserID)
	if err != nil {
		return Status{}, err
	}
	s := Status{Connectors: []Connector{}, OrphanedCredentials: []string{}, ConfigError: cfg.ConfigError}
	for _, cs := range a.Upstreams.Status() {
		c, err := a.connector(ctx, cs, counts)
		if err != nil {
			return Status{}, err
		}
		s.Connectors = append(s.Connectors, c)
	}
	creds, err := a.Store.ListCredentialConnectors(ctx, a.UserID)
	if err != nil {
		return Status{}, fmt.Errorf("orphaned credentials: %w", err)
	}
	for _, c := range creds {
		if !slices.Contains(cfg.Connectors, c) {
			s.OrphanedCredentials = append(s.OrphanedCredentials, c)
		}
	}
	return s, nil
}

// connector is cs's row, with its tool count from counts, its last sync
// from the store, and its token's expiry from Credentials. When the last
// sync or the expiry can't be read, it returns the row without it, and the
// error.
func (a api) connector(ctx context.Context, cs upstream.ConnectorStatus, counts map[string]int) (Connector, error) {
	c := Connector{
		Name:  cs.Connector,
		State: cs.State,
		Since: cs.Since.UTC(),
		Tools: counts[cs.Connector],
	}
	if adv := cs.Advice(); adv.Summary != "" {
		c.Advice = &Advice{Summary: adv.Summary, Action: adv.Action, Link: adv.Link}
	}
	rec, err := a.Store.LastSync(ctx, a.UserID, cs.Connector)
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return c, err
	default:
		c.LastSync = &Sync{At: rec.At.UTC(), Error: rec.Error}
	}
	if a.Credentials != nil {
		exp, err := a.Credentials.TokenExpiry(ctx, cs.Connector)
		if err != nil {
			return c, fmt.Errorf("token expiry of %s: %w", cs.Connector, err)
		}
		if !exp.IsZero() {
			exp = exp.UTC()
			c.TokenExpiresAt = &exp
		}
	}
	return c, nil
}
