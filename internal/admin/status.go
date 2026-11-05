// Package admin holds the daemon's admin API handlers, which httpd routes
// behind its loopback and bearer guards (design §7.7), and the response
// shapes those handlers and the CLI share. The shapes are a public
// contract: `wayfindr status --json` prints them as they arrive.
package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/rs/zerolog"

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

// Connector is one connector's row in Status.
type Connector struct {
	Name  string         `json:"name"`
	State upstream.State `json:"state"`
	// Since is when the connector entered State, in UTC.
	Since time.Time `json:"since"`
	// Reason is technical text for logs and status; Advice is what to
	// show a user.
	Reason string        `json:"reason,omitempty"`
	Kind   upstream.Kind `json:"kind,omitempty"`
	Case   upstream.Case `json:"case,omitempty"`
	// Ref names the missing reference of a missing_value connector, as
	// "secret:<name>" or "env:<NAME>".
	Ref string `json:"ref,omitempty"`
	// Advice says what the connector's state means and how to fix it. It
	// is absent for starting and ready connectors, and for a connector
	// whose state has no error behind it.
	Advice *Advice `json:"advice,omitempty"`
	// Tools is the number of the connector's catalog entries.
	Tools int `json:"tools"`
	// LastSync is the connector's last recorded sync; absent before the
	// first.
	LastSync *Sync `json:"last_sync,omitempty"`
	// TokenExpiresAt is when the connector's OAuth access token expires;
	// absent when it has none or the expiry is unknown.
	// TODO(wayfindr-141): fill from the credential's token.
	TokenExpiresAt *time.Time `json:"token_expires_at,omitempty"`
}

// Advice is upstream.Advice as JSON.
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

// Upstreams reports connector states. *upstream.Manager satisfies it.
type Upstreams interface {
	Status() []upstream.ConnectorStatus
}

// StatusStore is the part of store.Store the status reads.
type StatusStore interface {
	ToolCounts(ctx context.Context, userID string) (map[string]int, error)
	LastSync(ctx context.Context, userID, connector string) (store.SyncRecord, error)
	ListCredentialConnectors(ctx context.Context, userID string) ([]string, error)
}

// ConfigState is what the daemon's current config contributes to Status.
type ConfigState struct {
	// Connectors names every connector in the running config.
	Connectors []string
	// ConfigError is why the last reload failed; empty when it did not.
	ConfigError string
}

// StatusOptions is what NewStatusHandler needs.
type StatusOptions struct {
	Upstreams Upstreams
	Store     StatusStore
	UserID    string
	// Config returns the daemon's current config state. It is called once
	// per request.
	Config func() ConfigState
	// AuthURL is the daemon's link that starts a connector's auth flow
	// (/auth/<connector>), which needs_auth advice points to.
	AuthURL func(connector string) string
	Logger  zerolog.Logger
}

// NewStatusHandler returns the GET /admin/status handler.
func NewStatusHandler(opts StatusOptions) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, err := status(r.Context(), opts)
		if err != nil {
			opts.Logger.Error().Err(err).Msg("admin status")
			http.Error(w, "status unavailable; see the daemon log", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s)
	})
}

func status(ctx context.Context, opts StatusOptions) (Status, error) {
	cfg := opts.Config()
	counts, err := opts.Store.ToolCounts(ctx, opts.UserID)
	if err != nil {
		return Status{}, err
	}
	s := Status{Connectors: []Connector{}, OrphanedCredentials: []string{}, ConfigError: cfg.ConfigError}
	for _, cs := range opts.Upstreams.Status() {
		c := Connector{
			Name:   cs.Connector,
			State:  cs.State,
			Since:  cs.Since.UTC(),
			Reason: cs.Reason,
			Kind:   cs.Kind,
			Case:   cs.Case,
			Ref:    cs.Ref,
			Advice: advise(cs, opts.AuthURL),
			Tools:  counts[cs.Connector],
		}
		rec, err := opts.Store.LastSync(ctx, opts.UserID, cs.Connector)
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return Status{}, err
		default:
			c.LastSync = &Sync{At: rec.At.UTC(), Error: rec.Error}
		}
		s.Connectors = append(s.Connectors, c)
	}
	creds, err := opts.Store.ListCredentialConnectors(ctx, opts.UserID)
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

// advise renders upstream's advice for a connector's state; nil when no
// error put the connector there. The status carries Kind, Case, and Ref
// but not the error's link, which for needs_auth is always the daemon's
// auth page.
func advise(cs upstream.ConnectorStatus, authURL func(string) string) *Advice {
	if cs.Kind == "" {
		return nil
	}
	e := &upstream.Error{Connector: cs.Connector, Kind: cs.Kind, Case: cs.Case, Ref: cs.Ref}
	if cs.Kind == upstream.KindNeedsAuth {
		e.Link = authURL(cs.Connector)
	}
	a := upstream.Advise(e)
	return &Advice{Summary: a.Summary, Action: a.Action, Link: a.Link}
}
