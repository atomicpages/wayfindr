// Package admin owns the daemon's admin API (design §7.7): its routes,
// their handlers, the request and response types, and the Client the CLI
// calls them with. httpd mounts New's handler at /admin/ behind its
// loopback Host, Origin, and bearer guards; admin checks none of them.
//
// An endpoint is one route in New, one handler, and one Client method, so
// the path and the JSON live in this package only. The response types are
// a public contract: `wayfindr status --json` prints them as they arrive.
package admin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// Upstreams reports connector states and reconnects the connectors a
// stored secret changes. *upstream.Manager satisfies it.
type Upstreams interface {
	Status() []upstream.ConnectorStatus
	// SecretChanged reconnects the connectors waiting on secret name and
	// returns their statuses, sorted by name, once each has settled.
	SecretChanged(ctx context.Context, name string) []upstream.ConnectorStatus
}

// Store is the part of store.Store the admin API reads and writes.
type Store interface {
	ToolCounts(ctx context.Context, userID string) (map[string]int, error)
	LastSync(ctx context.Context, userID, connector string) (store.SyncRecord, error)
	ListCredentialConnectors(ctx context.Context, userID string) ([]string, error)
	PutSecret(ctx context.Context, userID, name string, sealed []byte) error
}

// ConfigState is what the daemon's current config contributes to Status.
type ConfigState struct {
	// Connectors names every connector in the running config.
	Connectors []string
	// ConfigError is why the last reload failed; empty when it did not.
	ConfigError string
}

// Options is what New needs. The daemon builds it once.
type Options struct {
	Upstreams Upstreams
	Store     Store
	UserID    string
	// Seal seals a secret's value for its row. The daemon seals with
	// resolve.SecretAAD(userID, name), the AAD the resolver opens with.
	Seal func(name string, value []byte) []byte
	// Config returns the daemon's current config state. It is called once
	// per status request.
	Config func() ConfigState
	// Flows starts and waits on auth flows.
	Flows Flows
	// Credentials revokes credentials and reads token expiries. Nil leaves
	// token_expires_at out of every row and answers a revoke with 501.
	Credentials Credentials
	Logger      zerolog.Logger
}

// The routes' paths. Client builds its requests from the same constants.
const (
	pathStatus  = "/admin/status"
	pathSecrets = "/admin/secrets/"
	pathAuth    = "/admin/auth/"
	pathFlows   = "/admin/auth/flows/"
	pathCreds   = "/admin/credentials/" //nolint:gosec // G101: a route, not a credential
)

// New returns the handler for every /admin/* route. A path it doesn't know
// gets 404, and a known path with the wrong method 405.
func New(opts Options) http.Handler {
	a := api{opts}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+pathStatus, a.status)
	mux.HandleFunc("PUT "+pathSecrets+"{name}", a.putSecret)
	mux.HandleFunc("POST "+pathAuth+"{connector}", a.startAuth)
	mux.HandleFunc("GET "+pathFlows+"{id}", a.waitAuth)
	mux.HandleFunc("DELETE "+pathCreds+"{connector}", a.revoke)
	return mux
}

// api holds the handlers' shared dependencies.
type api struct{ Options }

// errBody means a request body is not exactly one JSON value of the
// expected shape.
var errBody = errors.New("malformed body")

// readJSON decodes r's body, at most limit bytes, into v. It refuses
// unknown fields and anything after the value. The error wraps
// *http.MaxBytesError for a body over limit and errBody otherwise; it
// never quotes the body, which may hold a secret.
func readJSON(w http.ResponseWriter, r *http.Request, limit int64, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil {
		if err = dec.Decode(&struct{}{}); errors.Is(err, io.EOF) {
			return nil
		}
	}
	if mbe := (*http.MaxBytesError)(nil); errors.As(err, &mbe) {
		return mbe
	}
	return errBody
}

// writeJSON answers 200 with v as JSON.
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	// The status line is sent; a failed write has nobody to tell.
	_ = json.NewEncoder(w).Encode(v)
}
