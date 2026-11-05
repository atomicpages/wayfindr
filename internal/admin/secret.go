package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// MaxSecretBody bounds the body of PUT /admin/secrets/{name}: a secret is
// a token or a key, never a file.
const MaxSecretBody = 64 << 10

// SecretValue is the body of PUT /admin/secrets/{name}.
type SecretValue struct {
	Value string `json:"value"`
}

// SecretSet is the response to PUT /admin/secrets/{name}.
type SecretSet struct {
	// Name is the secret's name.
	Name string `json:"name"`
	// Retried are the connectors that were waiting on the secret
	// (missing_value on "secret:<name>"), sorted by name, each in the state
	// its reconnect left it in. Always an array.
	Retried []Retried `json:"retried"`
}

// Retried is one connector's outcome after a secret it waited on was set.
type Retried struct {
	Name  string         `json:"name"`
	State upstream.State `json:"state"`
	// Reason, Kind, Case, Ref, and Advice are as in Connector: absent once
	// the connector is ready.
	Reason string        `json:"reason,omitempty"`
	Kind   upstream.Kind `json:"kind,omitempty"`
	Case   upstream.Case `json:"case,omitempty"`
	Ref    string        `json:"ref,omitempty"`
	Advice *Advice       `json:"advice,omitempty"`
}

// Retrier reports connector states and reconnects one. *upstream.Manager
// satisfies it.
type Retrier interface {
	Upstreams
	Retry(ctx context.Context, name string) error
}

// SecretStore is the part of store.Store that setting a secret writes.
type SecretStore interface {
	PutSecret(ctx context.Context, userID, name string, sealed []byte) error
}

// SecretOptions is what NewSecretHandler needs.
type SecretOptions struct {
	Upstreams Retrier
	Store     SecretStore
	UserID    string
	// Seal seals a secret's value for its row. The daemon seals with
	// resolve.SecretAAD(userID, name), the AAD the resolver opens with.
	Seal func(name string, value []byte) []byte
	// AuthURL is as in StatusOptions.
	AuthURL func(connector string) string
	Logger  zerolog.Logger
}

// NewSecretHandler returns the PUT /admin/secrets/{name} handler. It seals
// and stores the value, then reconnects every connector waiting on the
// secret and reports how each came out. Connectors that already resolved
// an older value pick the new one up on their next connect (design §4).
// It never logs the value or the request body (design §9).
func NewSecretHandler(opts SecretOptions) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if !config.ValidSecretName(name) {
			// %.64q bounds the echoed name.
			http.Error(w, fmt.Sprintf("secret name %.64q must match %s", name, config.SecretNameGrammar), http.StatusBadRequest)
			return
		}
		var body SecretValue
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxSecretBody))
		if err := dec.Decode(&body); err != nil {
			// The decode error may quote the body, so it is not passed on.
			if mbe := (*http.MaxBytesError)(nil); errors.As(err, &mbe) {
				http.Error(w, "secret value is too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, `body must be {"value": "…"}`, http.StatusBadRequest)
			return
		}
		if body.Value == "" {
			http.Error(w, "secret value is empty", http.StatusBadRequest)
			return
		}
		ctx := r.Context()
		if err := opts.Store.PutSecret(ctx, opts.UserID, name, opts.Seal(name, []byte(body.Value))); err != nil {
			opts.Logger.Error().Err(err).Str("secret", name).Msg("store secret")
			http.Error(w, "storing the secret failed; see the daemon log", http.StatusInternalServerError)
			return
		}
		opts.Logger.Info().Str("secret", name).Msg("secret set")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(SecretSet{Name: name, Retried: retryWaiting(ctx, opts, name)})
	})
}

// retryWaiting reconnects, in parallel, the connectors waiting on secret
// name, and returns their states once each connect has settled.
func retryWaiting(ctx context.Context, opts SecretOptions, name string) []Retried {
	ref := string(config.RefSecret) + ":" + name
	var waiting []string
	for _, cs := range opts.Upstreams.Status() {
		if cs.Kind == upstream.KindMissingValue && cs.Ref == ref {
			waiting = append(waiting, cs.Connector)
		}
	}
	var wg sync.WaitGroup
	for _, c := range waiting {
		wg.Go(func() {
			// The outcome is read back from Status below, which also holds
			// the reason and advice for a connector that is still failing.
			if err := opts.Upstreams.Retry(ctx, c); err != nil {
				opts.Logger.Debug().Err(err).Str("connector", c).Msg("connector still failing after secret set")
			}
		})
	}
	wg.Wait()

	retried := []Retried{}
	for _, cs := range opts.Upstreams.Status() {
		if !slices.Contains(waiting, cs.Connector) {
			continue
		}
		retried = append(retried, Retried{
			Name:   cs.Connector,
			State:  cs.State,
			Reason: cs.Reason,
			Kind:   cs.Kind,
			Case:   cs.Case,
			Ref:    cs.Ref,
			Advice: advise(cs, opts.AuthURL),
		})
	}
	slices.SortFunc(retried, func(a, b Retried) int { return strings.Compare(a.Name, b.Name) })
	return retried
}
